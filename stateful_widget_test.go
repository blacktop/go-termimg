package termimg

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"
	"time"
)

func TestStatefulWidgetSkipsForSmallViewport(t *testing.T) {
	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")

	img := New(image.NewRGBA(image.Rect(0, 0, 10, 10)))
	widget := NewStatefulImageWidget(img).SetMinimumCells(2, 2).SetProtocol(Halfblocks)

	outcome := widget.RenderInto(1, 1)
	if !outcome.Skipped {
		t.Fatalf("expected render to be skipped for small viewport")
	}
}

func TestStatefulWidgetFitsWithinViewport(t *testing.T) {
	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")

	img := New(image.NewRGBA(image.Rect(0, 0, 50, 30)))
	widget := NewStatefulImageWidget(img).SetProtocol(Halfblocks)

	outcome := widget.RenderInto(10, 4)
	if outcome.Err != nil {
		t.Fatalf("render failed: %v", outcome.Err)
	}
	if outcome.Skipped {
		t.Fatalf("render unexpectedly skipped")
	}
	if outcome.Width > 10 || outcome.Height > 4 {
		t.Fatalf("render size exceeded viewport: %dx%d", outcome.Width, outcome.Height)
	}
	if outcome.Output == "" {
		t.Fatalf("expected non-empty render output")
	}
}

func TestAsyncRenderWorkerProducesLatestResult(t *testing.T) {
	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")

	img := New(image.NewRGBA(image.Rect(0, 0, 20, 20)))
	worker := NewAsyncRenderWorker(img, AsyncWorkerOptions{Workers: 1})
	t.Cleanup(worker.Close)

	worker.Schedule(renderRequest{width: 3, height: 3, protocol: Halfblocks, scale: ScaleFit})

	res := waitForResult(t, worker, 2*time.Second)
	if res.Err != nil {
		t.Fatalf("worker render failed: %v", res.Err)
	}
	if res.Width != 3 || res.Height != 3 {
		t.Fatalf("unexpected render dimensions %dx%d", res.Width, res.Height)
	}
	if res.Output == "" {
		t.Fatalf("expected render output")
	}
}

func TestStatefulWidgetAsyncPendingThenReady(t *testing.T) {
	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")

	img := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	widget := NewStatefulImageWidget(img).
		SetProtocol(Halfblocks).
		EnableAsync(1)
	t.Cleanup(widget.Close)

	first := widget.RenderInto(8, 4)
	if first.Err != nil {
		t.Fatalf("initial render errored: %v", first.Err)
	}
	if first.Output == "" && !first.Pending {
		t.Fatalf("expected pending or rendered output on first call")
	}

	res := waitForResult(t, widget.worker, 2*time.Second)
	if res.Err != nil {
		t.Fatalf("async render failed: %v", res.Err)
	}

	second := widget.RenderInto(8, 4)
	if second.Pending {
		t.Fatalf("render still pending after worker completion")
	}
	if second.Output == "" {
		t.Fatalf("expected final render output")
	}
}

func waitForResult(t *testing.T, worker *AsyncRenderWorker, timeout time.Duration) RenderOutcome {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if res, ok := worker.TryLatest(); ok {
			return res
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for worker result")
	return RenderOutcome{}
}

func TestStatefulWidgetRetiresTheKittyImageItReplaces(t *testing.T) {
	withoutTmux(t)
	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	ClearFeatureCache()
	t.Cleanup(ClearFeatureCache)

	img := New(image.NewRGBA(image.Rect(0, 0, 16, 16))).ImageNum(5)
	widget := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch)

	first := widget.RenderInto(4, 2)
	if first.Err != nil {
		t.Fatalf("first render failed: %v", first.Err)
	}
	if first.kittyImageID == 0 {
		t.Fatalf("first render recorded no Kitty image ID")
	}
	if strings.Contains(first.Output, "I=5") {
		t.Errorf("render transmitted by image number, which cannot be deleted per widget")
	}
	if strings.Contains(first.Output, "a=d") {
		t.Errorf("first render has nothing to retire, got a delete")
	}

	repeat := widget.RenderInto(4, 2)
	if repeat.Output != first.Output {
		t.Errorf("an unchanged viewport must reuse the render without a delete")
	}

	second := widget.RenderInto(6, 3)
	if second.Err != nil {
		t.Fatalf("second render failed: %v", second.Err)
	}
	if second.kittyImageID == first.kittyImageID {
		t.Fatalf("resized render reused the image ID")
	}
	if !strings.HasSuffix(second.Output, kittyDeleteCommand(first.kittyImageID)) {
		t.Errorf("resized render must end by deleting the image it replaces")
	}

	again := widget.RenderInto(6, 3)
	if strings.Contains(again.Output, "a=d") {
		t.Errorf("the delete must be returned once, not with the cached render")
	}
	if !strings.Contains(again.Output, fmt.Sprintf("i=%d,", second.kittyImageID)) {
		t.Errorf("cached render lost its transmission")
	}

	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	ClearFeatureCache()
	fallback := widget.RenderInto(6, 3)
	if fallback.Err != nil {
		t.Fatalf("fallback render failed: %v", fallback.Err)
	}
	if strings.Contains(fallback.Output, "\x1b_Ga=T") {
		t.Errorf("render after invalidation still used Kitty")
	}
	if !strings.HasSuffix(fallback.Output, kittyDeleteCommand(second.kittyImageID)) {
		t.Errorf("falling back must delete the Kitty image the widget displayed")
	}
}

func TestStatefulWidgetAsyncRetiresTheKittyImageItReplaces(t *testing.T) {
	withoutTmux(t)
	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	ClearFeatureCache()
	t.Cleanup(ClearFeatureCache)

	img := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	widget := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch).EnableAsync(1)
	t.Cleanup(widget.Close)

	renderUntilReady := func(width, height int) RenderOutcome {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			outcome := widget.RenderInto(width, height)
			if outcome.Err != nil {
				t.Fatalf("render failed: %v", outcome.Err)
			}
			if !outcome.Pending && outcome.Output != "" {
				return outcome
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for a %dx%d render", width, height)
		return RenderOutcome{}
	}

	first := renderUntilReady(4, 2)
	second := renderUntilReady(6, 3)
	if second.kittyImageID == first.kittyImageID {
		t.Fatalf("resized render reused the image ID")
	}
	if !strings.HasSuffix(second.Output, kittyDeleteCommand(first.kittyImageID)) {
		t.Errorf("the first ready render at the new size must delete the image it replaces")
	}
}

func TestWidgetsSharingAWorkerOwnTheirKittyImages(t *testing.T) {
	withoutTmux(t)
	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	ClearFeatureCache()
	t.Cleanup(ClearFeatureCache)

	img := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	worker := NewAsyncRenderWorker(img, AsyncWorkerOptions{Workers: 2})
	t.Cleanup(worker.Close)
	first := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch).WithWorker(worker)
	second := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch).WithWorker(worker)

	renderUntilReady := func(widget *StatefulImageWidget, width, height int) RenderOutcome {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			outcome := widget.RenderInto(width, height)
			if outcome.Err != nil {
				t.Fatalf("render failed: %v", outcome.Err)
			}
			if !outcome.Pending && outcome.Output != "" {
				return outcome
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for a %dx%d render", width, height)
		return RenderOutcome{}
	}

	firstOutcome := renderUntilReady(first, 4, 2)
	secondOutcome := renderUntilReady(second, 4, 2)
	if firstOutcome.kittyImageID == secondOutcome.kittyImageID {
		t.Fatalf("widgets sharing a worker were given the same Kitty image ID")
	}

	resized := renderUntilReady(first, 6, 3)
	if !strings.HasSuffix(resized.Output, kittyDeleteCommand(firstOutcome.kittyImageID)) {
		t.Errorf("resizing a widget must delete the image that widget displayed")
	}
	if strings.Contains(resized.Output, kittyDeleteCommand(secondOutcome.kittyImageID)) {
		t.Errorf("resizing one widget deleted the other widget's image")
	}

	unchanged := renderUntilReady(second, 4, 2)
	if unchanged.kittyImageID != secondOutcome.kittyImageID || strings.Contains(unchanged.Output, "a=d") {
		t.Errorf("the other widget's render changed when its neighbour was resized")
	}
}

func TestAsyncWorkerKeepsTheNewestRequestWhenRendersFinishOutOfOrder(t *testing.T) {
	worker := newAsyncRenderWorker(New(image.NewRGBA(image.Rect(0, 0, 8, 8))))
	const consumer = 7

	older := renderRequest{width: 4, height: 2, protocol: Halfblocks}
	newer := renderRequest{width: 6, height: 3, protocol: Halfblocks}

	worker.schedule(consumer, older)
	olderJob, ok := worker.next()
	if !ok {
		t.Fatalf("no job for the older request")
	}
	worker.schedule(consumer, newer)
	newerJob, ok := worker.next()
	if !ok {
		t.Fatalf("no job for the newer request")
	}

	worker.complete(newerJob, RenderOutcome{Output: "newer", request: newer})
	worker.complete(olderJob, RenderOutcome{Output: "older", request: older})

	latest, ok := worker.latest(consumer)
	if !ok || latest.Output != "newer" {
		t.Fatalf("latest render is %q, want the render of the newer request", latest.Output)
	}
	if newest, ok := worker.TryLatest(); !ok || newest.Output != "newer" {
		t.Errorf("TryLatest returned %q, want the render of the newer request", newest.Output)
	}

	worker.schedule(consumer, newer)
	if len(worker.ready) != 0 {
		t.Errorf("an already satisfied request was queued again")
	}
}

func TestAsyncWorkerCloseIsIdempotent(t *testing.T) {
	worker := NewAsyncRenderWorker(New(image.NewRGBA(image.Rect(0, 0, 8, 8))), AsyncWorkerOptions{})
	worker.Close()
	worker.Close()
}

func TestClosingABorrowingWidgetLeavesTheSharedWorkerRunning(t *testing.T) {
	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	ClearFeatureCache()
	t.Cleanup(ClearFeatureCache)

	img := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	worker := NewAsyncRenderWorker(img, AsyncWorkerOptions{Workers: 1})
	t.Cleanup(worker.Close)
	first := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch).WithWorker(worker)
	second := NewStatefulImageWidget(img).SetScaleMode(ScaleStretch).WithWorker(worker)

	renderUntilReady := func(widget *StatefulImageWidget, width, height int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			outcome := widget.RenderInto(width, height)
			if outcome.Err != nil {
				t.Fatalf("render failed: %v", outcome.Err)
			}
			if !outcome.Pending && outcome.Output != "" {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for a %dx%d render", width, height)
	}

	renderUntilReady(first, 4, 2)
	renderUntilReady(second, 4, 2)

	first.Close()
	if _, held := worker.latest(first.id); held {
		t.Errorf("the closed widget's render is still held by the shared worker")
	}

	renderUntilReady(second, 6, 3)
}

func TestClosingAWidgetStopsTheWorkerItCreated(t *testing.T) {
	widget := NewStatefulImageWidget(New(image.NewRGBA(image.Rect(0, 0, 8, 8)))).EnableAsync(1)
	worker := widget.worker

	widget.Close()

	worker.mu.Lock()
	stopped := worker.stopped
	worker.mu.Unlock()
	if !stopped {
		t.Errorf("Close left the widget's own worker running")
	}
	widget.Close()
}

func TestAsyncWorkerDiscardsARenderForAReleasedConsumer(t *testing.T) {
	worker := newAsyncRenderWorker(New(image.NewRGBA(image.Rect(0, 0, 8, 8))))
	const consumer = 7

	worker.schedule(consumer, renderRequest{width: 4, height: 2, protocol: Halfblocks})
	job, ok := worker.next()
	if !ok {
		t.Fatalf("no job for the request")
	}
	worker.release(consumer)
	worker.complete(job, RenderOutcome{Output: "late"})

	if _, held := worker.latest(consumer); held {
		t.Errorf("a render finished after release was stored")
	}

	worker.schedule(consumer, renderRequest{width: 4, height: 2, protocol: Halfblocks})
	worker.release(consumer)
	if len(worker.ready) != 0 {
		t.Errorf("a released consumer still has a request waiting")
	}
}

func TestReplacingAWorkerDropsTheCachedRender(t *testing.T) {
	withoutTmux(t)
	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	ClearFeatureCache()
	t.Cleanup(ClearFeatureCache)

	solid := func(c color.RGBA) *Image {
		pixels := image.NewRGBA(image.Rect(0, 0, 16, 16))
		draw.Draw(pixels, pixels.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
		return New(pixels)
	}
	red := solid(color.RGBA{R: 255, A: 255})
	redWorker := NewAsyncRenderWorker(red, AsyncWorkerOptions{})
	t.Cleanup(redWorker.Close)
	blueWorker := NewAsyncRenderWorker(solid(color.RGBA{B: 255, A: 255}), AsyncWorkerOptions{})
	t.Cleanup(blueWorker.Close)

	widget := NewStatefulImageWidget(red).SetScaleMode(ScaleStretch).WithWorker(redWorker)
	renderUntilReady := func() RenderOutcome {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			outcome := widget.RenderInto(4, 2)
			if outcome.Err != nil {
				t.Fatalf("render failed: %v", outcome.Err)
			}
			if !outcome.Pending && outcome.Output != "" {
				return outcome
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for a render")
		return RenderOutcome{}
	}

	fromRed := renderUntilReady()

	widget.WithWorker(blueWorker)
	if pending := widget.RenderInto(4, 2); pending.Output == fromRed.Output {
		t.Errorf("the first render after changing workers returned the old worker's output")
	}
	fromBlue := renderUntilReady()

	if _, asked := blueWorker.latest(widget.id); !asked {
		t.Errorf("the new worker never rendered for the widget")
	}
	if fromBlue.kittyImageID == fromRed.kittyImageID {
		t.Fatalf("the widget kept the old worker's image")
	}
	if !strings.HasSuffix(fromBlue.Output, kittyDeleteCommand(fromRed.kittyImageID)) {
		t.Errorf("the new worker's render must delete the image the old worker's render displayed")
	}
}

func TestReleasingAConsumerRemovesItsRenderFromTryLatest(t *testing.T) {
	worker := newAsyncRenderWorker(New(image.NewRGBA(image.Rect(0, 0, 8, 8))))
	render := func(consumer uint64, output string) {
		t.Helper()
		worker.schedule(consumer, renderRequest{width: int(consumer), height: 1, protocol: Halfblocks})
		job, ok := worker.next()
		if !ok {
			t.Fatalf("no job for consumer %d", consumer)
		}
		worker.complete(job, RenderOutcome{Output: output})
	}

	render(1, "first")
	render(2, "second")
	if newest, ok := worker.TryLatest(); !ok || newest.Output != "second" {
		t.Fatalf("TryLatest returned %q, want the latest render", newest.Output)
	}

	worker.release(2)
	if newest, ok := worker.TryLatest(); !ok || newest.Output != "first" {
		t.Errorf("TryLatest returned %q after release, want the newest render still held", newest.Output)
	}

	worker.release(1)
	if newest, ok := worker.TryLatest(); ok {
		t.Errorf("TryLatest returned %q with every consumer released", newest.Output)
	}
}
