package termimg

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// RenderOutcome describes the result of rendering a widget into a viewport.
// Pending is true when an async render is in-flight and the returned Output
// may still be from a previous size. Skipped indicates the viewport was too
// small to render anything safely.
type RenderOutcome struct {
	Output   string
	Width    int
	Height   int
	Duration time.Duration
	Err      error
	Pending  bool
	Skipped  bool

	// The request this render satisfies.
	request renderRequest
	// Kitty image ID this render transmitted, or 0 for other protocols.
	kittyImageID uint32
}

// AsyncWorkerOptions configures the render worker.
type AsyncWorkerOptions struct {
	Workers int // number of goroutines to use; defaults to 1

	// Deprecated: Queue is ignored. The worker keeps one pending request per
	// widget and always renders the latest, so there is no queue to size.
	Queue int
}

// renderRequest is the minimal set of fields needed to reproduce a render.
type renderRequest struct {
	width    int
	height   int
	protocol Protocol
	scale    ScaleMode
	virtual  bool
	zIndex   int

	// Feature-cache generation the request was made in. Detection decides the
	// Auto protocol and the cell size, so a new generation is a new request.
	generation uint64
}

// AsyncRenderWorker renders images on background goroutines so callers can
// keep UI loops responsive.
//
// Each consumer (a widget, or the worker's own Schedule and TryLatest) has its
// own slot holding its most recent request and its latest render. A newer
// request replaces one that has not started, and a render is kept only if it
// answers a later request than the render already held, so renders that finish
// out of order cannot replace a newer one.
type AsyncRenderWorker struct {
	base *Image

	mu        sync.Mutex
	wake      *sync.Cond
	wg        sync.WaitGroup
	stopped   bool
	lastSeq   uint64
	consumers map[uint64]*renderSlot
	ready     []uint64 // consumers with a request waiting, oldest first

	// Render answering the latest request of any consumer still attached.
	newest         RenderOutcome
	newestSeq      uint64
	newestConsumer uint64
}

// renderSlot is one consumer's state in an AsyncRenderWorker.
type renderSlot struct {
	requested    renderRequest
	requestedSeq uint64 // 0 until the first request
	waiting      bool   // requested has not been picked up yet
	result       RenderOutcome
	resultSeq    uint64 // sequence of the request result answers; 0 for none
}

// renderJob is a request a worker goroutine has picked up.
type renderJob struct {
	consumer uint64
	seq      uint64
	request  renderRequest
}

// directConsumer is the slot used by Schedule and TryLatest.
const directConsumer uint64 = 0

// NewAsyncRenderWorker starts a worker for the provided image.
func NewAsyncRenderWorker(img *Image, opts AsyncWorkerOptions) *AsyncRenderWorker {
	workers := opts.Workers
	if workers <= 0 {
		workers = 1
	}

	w := newAsyncRenderWorker(img)
	for range workers {
		w.wg.Go(w.loop)
	}
	return w
}

// newAsyncRenderWorker builds a worker without starting its goroutines.
func newAsyncRenderWorker(img *Image) *AsyncRenderWorker {
	w := &AsyncRenderWorker{
		base:      cloneImage(img),
		consumers: make(map[uint64]*renderSlot),
	}
	w.wake = sync.NewCond(&w.mu)
	return w
}

// Close stops all worker goroutines. It is safe to call more than once.
func (w *AsyncRenderWorker) Close() {
	w.mu.Lock()
	w.stopped = true
	w.wake.Broadcast()
	w.mu.Unlock()

	w.wg.Wait()
}

// Schedule enqueues a render request. If an identical request is already the
// most recent, it is skipped. A request that has not started is replaced, so
// the worker always renders the latest viewport.
func (w *AsyncRenderWorker) Schedule(req renderRequest) {
	w.schedule(directConsumer, req)
}

// TryLatest returns the render answering the most recent request completed so
// far, across everything using this worker.
func (w *AsyncRenderWorker) TryLatest() (RenderOutcome, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.newest, w.newestSeq != 0
}

// schedule records req as consumer's current request.
func (w *AsyncRenderWorker) schedule(consumer uint64, req renderRequest) {
	w.mu.Lock()
	defer w.mu.Unlock()

	slot := w.consumers[consumer]
	if slot == nil {
		slot = &renderSlot{}
		w.consumers[consumer] = slot
	}
	if slot.requestedSeq != 0 && sameRequest(req, slot.requested) {
		return
	}

	w.lastSeq++
	slot.requested = req
	slot.requestedSeq = w.lastSeq
	if !slot.waiting {
		slot.waiting = true
		w.ready = append(w.ready, consumer)
		w.wake.Signal()
	}
}

// latest returns consumer's most recent render, if it has one.
func (w *AsyncRenderWorker) latest(consumer uint64) (RenderOutcome, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	slot := w.consumers[consumer]
	if slot == nil || slot.resultSeq == 0 {
		return RenderOutcome{}, false
	}
	return slot.result, true
}

// release forgets consumer: its pending request and its render. A render in
// progress for it is discarded when it finishes.
func (w *AsyncRenderWorker) release(consumer uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	delete(w.consumers, consumer)
	w.ready = slices.DeleteFunc(w.ready, func(waiting uint64) bool { return waiting == consumer })

	if w.newestSeq == 0 || w.newestConsumer != consumer {
		return
	}
	// The newest render was the released consumer's; fall back to the newest
	// one still held.
	w.newest, w.newestSeq, w.newestConsumer = RenderOutcome{}, 0, 0
	for id, slot := range w.consumers {
		if slot.resultSeq > w.newestSeq {
			w.newest, w.newestSeq, w.newestConsumer = slot.result, slot.resultSeq, id
		}
	}
}

// next blocks until a request is waiting and returns it, or returns false
// once the worker is closed.
func (w *AsyncRenderWorker) next() (renderJob, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for !w.stopped && len(w.ready) == 0 {
		w.wake.Wait()
	}
	if w.stopped {
		return renderJob{}, false
	}

	consumer := w.ready[0]
	w.ready = w.ready[1:]
	slot := w.consumers[consumer]
	slot.waiting = false
	return renderJob{consumer: consumer, seq: slot.requestedSeq, request: slot.requested}, true
}

// complete stores the render for job unless its consumer has been released or
// already holds the render of a later request.
func (w *AsyncRenderWorker) complete(job renderJob, res RenderOutcome) {
	w.mu.Lock()
	defer w.mu.Unlock()

	slot := w.consumers[job.consumer]
	if slot == nil {
		// The consumer was released while this was rendering.
		return
	}
	if job.seq > slot.resultSeq {
		slot.result = res
		slot.resultSeq = job.seq
	}
	if job.seq > w.newestSeq {
		w.newest, w.newestSeq, w.newestConsumer = res, job.seq, job.consumer
	}
}

// loop consumes render requests and executes them.
func (w *AsyncRenderWorker) loop() {
	for {
		job, ok := w.next()
		if !ok {
			return
		}
		w.complete(job, renderOnce(w.base, job.request))
	}
}

// StatefulImageWidget tracks viewport size and re-renders only when needed.
// It can operate synchronously or with an AsyncRenderWorker for background
// rendering.
//
// Each render transmits under its own Kitty image ID, so an ImageNum set on
// the source Image is ignored. When RenderInto returns a render that replaces
// an earlier one, its Output ends with the command deleting the earlier image.
type StatefulImageWidget struct {
	id        uint64 // this widget's slot in a shared AsyncRenderWorker
	image     *Image
	protocol  Protocol
	scaleMode ScaleMode
	minWidth  int
	minHeight int
	virtual   bool
	zIndex    int

	worker     *AsyncRenderWorker
	ownsWorker bool // worker was created by EnableAsync, not supplied

	mu         sync.Mutex
	lastResult RenderOutcome

	// Kitty image ID of the render most recently handed to the caller.
	deliveredImageID uint32
}

var lastStatefulWidgetID atomic.Uint64

// NewStatefulImageWidget creates a widget that can adapt to changing viewports.
func NewStatefulImageWidget(img *Image) *StatefulImageWidget {
	return &StatefulImageWidget{
		id:        lastStatefulWidgetID.Add(1),
		image:     img,
		protocol:  Auto,
		scaleMode: ScaleFit,
		minWidth:  1,
		minHeight: 1,
	}
}

// SetProtocol overrides the protocol used for rendering.
func (w *StatefulImageWidget) SetProtocol(protocol Protocol) *StatefulImageWidget {
	w.protocol = protocol
	return w
}

// SetScaleMode controls how the image scales inside the viewport.
func (w *StatefulImageWidget) SetScaleMode(mode ScaleMode) *StatefulImageWidget {
	w.scaleMode = mode
	return w
}

// SetMinimumCells configures the minimum width/height (in cells) required
// before rendering. Calls with smaller viewports will be skipped.
func (w *StatefulImageWidget) SetMinimumCells(minWidth, minHeight int) *StatefulImageWidget {
	if minWidth < 1 {
		minWidth = 1
	}
	if minHeight < 1 {
		minHeight = 1
	}
	w.minWidth = minWidth
	w.minHeight = minHeight
	return w
}

// EnableAsync spins up a background worker owned by this widget, replacing
// any worker it had. workers<=0 defaults to 1.
func (w *StatefulImageWidget) EnableAsync(workers int) *StatefulImageWidget {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.detachWorker()
	w.worker = NewAsyncRenderWorker(w.image, AsyncWorkerOptions{Workers: workers})
	w.ownsWorker = true
	return w
}

// WithWorker attaches a caller-supplied worker. Several widgets may share one
// worker: each has its own requests and renders, so each owns the Kitty image
// it displays. The worker renders its own image, not the widget's. The caller
// keeps ownership of the worker and closes it; closing the widget only
// releases the widget's render.
func (w *StatefulImageWidget) WithWorker(worker *AsyncRenderWorker) *StatefulImageWidget {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.detachWorker()
	w.worker = worker
	w.ownsWorker = false
	return w
}

// SetVirtual toggles Kitty virtual placement support.
func (w *StatefulImageWidget) SetVirtual(virtual bool) *StatefulImageWidget {
	w.virtual = virtual
	return w
}

// SetZIndex sets Kitty z-index ordering.
func (w *StatefulImageWidget) SetZIndex(z int) *StatefulImageWidget {
	w.zIndex = z
	return w
}

// Close stops a worker created by EnableAsync. A worker supplied through
// WithWorker belongs to the caller and may serve other widgets, so Close only
// releases this widget's render from it.
func (w *StatefulImageWidget) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.detachWorker()
}

// detachWorker stops the widget's own worker, or releases its slot in a
// borrowed one, and leaves the widget without a worker. The cached render is
// dropped because whatever renders next may use a different image; the ID of
// the image already delivered is kept so the next render retires it. w.mu
// must be held.
func (w *StatefulImageWidget) detachWorker() {
	w.lastResult = RenderOutcome{}
	if w.worker == nil {
		return
	}
	if w.ownsWorker {
		w.worker.Close()
	} else {
		w.worker.release(w.id)
	}
	w.worker = nil
	w.ownsWorker = false
}

// RenderInto renders the widget into a viewport of width x height cells. When
// async is enabled, Pending will be true until the worker finishes a render that
// matches the current target size.
func (w *StatefulImageWidget) RenderInto(width, height int) RenderOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.image == nil {
		return RenderOutcome{Err: fmt.Errorf("no image configured")}
	}

	bounds := w.image.currentBounds()
	targetW, targetH := targetSize(width, height, bounds.Dx(), bounds.Dy(), w.scaleMode)
	if targetW < w.minWidth || targetH < w.minHeight {
		return RenderOutcome{Skipped: true, Width: targetW, Height: targetH}
	}

	req := renderRequest{
		width:    targetW,
		height:   targetH,
		protocol: w.protocol,
		scale:    w.scaleMode,
		virtual:  w.virtual,
		zIndex:   w.zIndex,

		generation: featureGeneration.Load(),
	}

	// If the last render already satisfies this request, reuse it.
	if sameRequest(req, w.lastResult.request) && w.lastResult.Output != "" && w.lastResult.Err == nil {
		return w.deliver(w.lastResult)
	}

	if w.worker != nil {
		w.worker.schedule(w.id, req)
		if res, ok := w.worker.latest(w.id); ok {
			w.lastResult = res
		}

		outcome := w.lastResult
		if !sameRequest(req, outcome.request) {
			outcome.Pending = true
		}
		return w.deliver(outcome)
	}

	res := renderOnce(w.image, req)
	w.lastResult = res
	return w.deliver(res)
}

// deliver hands a render to the caller. When it replaces a Kitty image the
// caller was given earlier, the delete for that image is appended to this
// copy of the output only, after the new image's transmission.
func (w *StatefulImageWidget) deliver(outcome RenderOutcome) RenderOutcome {
	if outcome.Err != nil || outcome.Output == "" || outcome.kittyImageID == w.deliveredImageID {
		return outcome
	}
	if w.deliveredImageID != 0 {
		outcome.Output += kittyDeleteImageSequence(w.deliveredImageID)
	}
	w.deliveredImageID = outcome.kittyImageID
	return outcome
}

// targetSize computes the desired render size in character cells, clamped to
// the viewport while preserving aspect ratios for fit/auto modes.
func targetSize(viewW, viewH, imgW, imgH int, mode ScaleMode) (int, int) {
	if viewW <= 0 || viewH <= 0 || imgW <= 0 || imgH <= 0 {
		return 0, 0
	}

	switch mode {
	case ScaleFill, ScaleStretch:
		return viewW, viewH
	case ScaleNone:
		if imgW > viewW {
			imgW = viewW
		}
		if imgH > viewH {
			imgH = viewH
		}
		return imgW, imgH
	default: // ScaleFit and ScaleAuto behave like fit at the widget level
		imgRatio := float64(imgW) / float64(imgH)
		targetW := viewW
		targetH := int(float64(targetW) / imgRatio)
		if targetH > viewH {
			targetH = viewH
			targetW = int(float64(targetH) * imgRatio)
		}
		if targetW < 1 {
			targetW = 1
		}
		if targetH < 1 {
			targetH = 1
		}
		return targetW, targetH
	}
}

// renderOnce performs a single render using the provided request parameters.
func renderOnce(base *Image, req renderRequest) RenderOutcome {
	if base == nil {
		return RenderOutcome{Err: fmt.Errorf("no image available"), Width: req.width, Height: req.height}
	}

	img := cloneImage(base)
	if img == nil {
		return RenderOutcome{Err: fmt.Errorf("failed to clone image"), Width: req.width, Height: req.height}
	}

	// Transmit under a unique image ID rather than a caller's image number,
	// which cannot identify this render for deletion.
	img.imageNum = 0
	img = img.Width(req.width).Height(req.height).Scale(req.scale).
		Protocol(req.protocol).Virtual(req.virtual).ZIndex(req.zIndex)

	start := time.Now()
	output, err := img.Render()
	outcome := RenderOutcome{
		Output:   output,
		Width:    req.width,
		Height:   req.height,
		Duration: time.Since(start),
		Err:      err,
		request:  req,
	}
	if err != nil {
		return outcome
	}

	renderer, err := img.GetRenderer()
	if err != nil {
		outcome.Err = fmt.Errorf("failed to get renderer after render: %w", err)
		return outcome
	}
	if kittyRenderer, ok := renderer.(*KittyRenderer); ok {
		outcome.kittyImageID = kittyRenderer.GetLastImageID()
	}
	return outcome
}

// sameRequest determines if two renderRequest values are identical.
func sameRequest(a, b renderRequest) bool {
	return a == b
}

// cloneImage duplicates the Image metadata so we can modify it per render
// without mutating the caller's instance.
func cloneImage(img *Image) *Image {
	if img == nil {
		return nil
	}
	copyImg := *img
	copyImg.renderer = nil
	return &copyImg
}
