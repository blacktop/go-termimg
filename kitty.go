package termimg

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// reference: https://github.com/kovidgoyal/kitty/tree/master/kittens/icat

const (
	DATA_RGBA_32_BIT = "f=32" // default
	DATA_RGBA_24_BIT = "f=24"
	DATA_PNG         = "f=100"

	ACTION_TRANSFER  = "a=T"
	ACTION_DELETE    = "a=d"
	ACTION_QUERY     = "a=q"
	ACTION_ANIMATE   = "a=a"
	ACTION_PLACEMENT = "a=p"

	COMPRESS_ZLIB = "0=z"

	TRANSFER_DIRECT = "t=d"
	TRANSFER_FILE   = "t=f"
	TRANSFER_TEMP   = "t=t"
	TRANSFER_SHARED = "t=s"

	// More flags for continuation
	MORE_CHUNKS = "m=1" // More chunks follow
	FINAL_CHUNK = "m=0" // Final chunk (default)

	// Virtual placement
	VIRTUAL_PLACEMENT = "U=1" // Create virtual placement

	DELETE_WITH_ID          = "d=i"
	DELETE_NEWEST           = "d=n"
	DELETE_AT_CURSOR        = "d=c"
	DELETE_ANIMATION_FRAMES = "d=a"

	SUPPRESS_OK  = "q=1"
	SUPPRESS_ERR = "q=2"
)

// AnimationOptions contains parameters for Kitty image animation
type AnimationOptions struct {
	DelayMs  int      // Delay between frames in milliseconds
	Loops    int      // Number of animation loops (0 = infinite)
	ImageIDs []string // List of image IDs to animate between
}

// PositionOptions contains parameters for precise image positioning
type PositionOptions struct {
	X      int // X coordinate in character cells
	Y      int // Y coordinate in character cells
	ZIndex int // Z-index for layering
}

// KittyOptions contains Kitty-specific rendering options
type KittyOptions struct {
	ImageID      string
	Placement    string
	UseUnicode   bool
	Animation    *AnimationOptions
	Position     *PositionOptions
	FileTransfer bool
	Compression  bool
	PNG          bool
	TempFile     bool
	ImageNum     int
}

// Global image ID counter for Kitty protocol to ensure unique IDs across all renderer instances
// Initialized with process ID + timestamp to prevent conflicts between program runs
var globalKittyImageID = uint32(os.Getpid()<<16) + uint32(time.Now().UnixMicro()&0xFFFF)

// Global image number counter for Unicode placeholders.
// IDs are 32-bit and encoded as: high byte via optional id_extra diacritic, low 24 bits via RGB.
// Starts at 1 to avoid 0 (which can be ambiguous in some color mappings).
var globalKittyImageNum uint32 = 1

// KittyRenderer implements the Renderer interface for Kitty graphics protocol
type KittyRenderer struct {
	imageID uint32
	lastID  uint32
	lastNum uint32 // Last image number used for Unicode placeholders
	// Image number of the last render when it was transmitted with I= and no
	// image ID. The terminal picks that image's ID, so lastID does not name it.
	lastNumbered uint32
	chunkSize    int
}

// Protocol returns the protocol type
func (r *KittyRenderer) Protocol() Protocol {
	return Kitty
}

// GetLastImageID returns the image ID that was assigned during the last render
func (r *KittyRenderer) GetLastImageID() uint32 {
	return r.lastID
}

func reserveUnicodeImageNum(opts *KittyOptions) (uint32, error) {
	const maxUnicodeImageNum = uint64(^uint32(0))

	if opts != nil && opts.ImageNum > 0 {
		if uint64(opts.ImageNum) > maxUnicodeImageNum {
			return 0, fmt.Errorf("unicode placeholders require image number <= 0xFFFFFFFF")
		}
		return uint32(opts.ImageNum), nil
	}

	imageNum := atomic.AddUint32(&globalKittyImageNum, 1)
	if imageNum == 0 {
		atomic.StoreUint32(&globalKittyImageNum, 1)
		imageNum = 1
	}

	return imageNum, nil
}

// Render generates the escape sequence for displaying the image
func (r *KittyRenderer) Render(img image.Image, opts RenderOptions) (string, error) {
	// Process the image (resize, dither, etc.)
	processed, err := processImage(img, opts)
	if err != nil {
		return "", fmt.Errorf("failed to process image: %w", err)
	}

	// Initialize renderer if needed
	if r.chunkSize == 0 {
		r.chunkSize = BASE64_CHUNK_SIZE
	}

	// Generate unique image ID using atomic counter to ensure uniqueness across all instances
	imageID := atomic.AddUint32(&globalKittyImageID, 1)

	// Get image bounds
	bounds := processed.Bounds()

	// Build the escape sequence
	var output strings.Builder

	// Calculate dimensions in cells
	fontW, fontH := opts.features.FontWidth, opts.features.FontHeight
	if fontW <= 0 || fontH <= 0 {
		fontW, fontH = 8, 16 // Fallback values
	}
	pixelWidth := bounds.Dx()
	pixelHeight := bounds.Dy()
	cols := pixelWidth / fontW
	rows := pixelHeight / fontH

	// If dimensions were specified in options, use those
	if opts.Width > 0 {
		cols = opts.Width
	}
	if opts.Height > 0 {
		rows = opts.Height
	}

	kittyOpts := opts.KittyOpts

	// Check if using Unicode placeholders - this uses a three-step flow:
	// transmit image data, create virtual placement (U=1), then draw placeholders.
	useUnicode := kittyOpts != nil && kittyOpts.UseUnicode

	if useUnicode {
		imageNum, err := reserveUnicodeImageNum(kittyOpts)
		if err != nil {
			return "", err
		}

		var data []byte
		unicodeFormat := DATA_RGBA_32_BIT
		if kittyOpts != nil && kittyOpts.PNG {
			unicodeFormat = DATA_PNG
			var buf bytes.Buffer
			if err := png.Encode(&buf, processed); err != nil {
				return "", fmt.Errorf("failed to encode png: %w", err)
			}
			data = buf.Bytes()
		} else {
			rgbaImg := image.NewRGBA(bounds)
			draw.Draw(rgbaImg, rgbaImg.Bounds(), processed, bounds.Min, draw.Src)
			data = rgbaImg.Pix
		}
		encoded := Base64Encode(data)

		// Step 1: Transmit image data in chunks (no immediate placement).
		remaining := encoded
		first := true
		for len(remaining) > 0 {
			chunk := remaining
			more := 0
			if len(remaining) > r.chunkSize {
				chunk = remaining[:r.chunkSize]
				remaining = remaining[r.chunkSize:]
				more = 1
			} else {
				remaining = ""
			}

			var seq string
			if first {
				if unicodeFormat == DATA_RGBA_32_BIT {
					seq = fmt.Sprintf("\x1b_Gf=32,s=%d,v=%d,t=d,i=%d,q=2,m=%d;%s\x1b\\",
						pixelWidth, pixelHeight, imageNum, more, chunk)
				} else {
					seq = fmt.Sprintf("\x1b_Gf=100,t=d,i=%d,q=2,m=%d;%s\x1b\\", imageNum, more, chunk)
				}
				first = false
			} else {
				seq = fmt.Sprintf("\x1b_Gm=%d;%s\x1b\\", more, chunk)
			}
			if inTmux() {
				seq = wrapTmuxPassthrough(seq)
			}
			output.WriteString(seq)
		}

		// Step 2: Create virtual placement that placeholders will reference.
		placementSeq := fmt.Sprintf("\x1b_Ga=p,U=1,i=%d,c=%d,r=%d,q=2\x1b\\", imageNum, cols, rows)
		if inTmux() {
			placementSeq = wrapTmuxPassthrough(placementSeq)
		}
		output.WriteString(placementSeq)

		// Step 3: Generate placeholder characters.
		placeholders := r.generateUnicodePlaceholders(imageNum, cols, rows)
		output.WriteString(placeholders)

		r.lastNum = imageNum
		r.lastID = imageNum
		r.lastNumbered = 0

		return output.String(), nil
	}

	// Standard (non-Unicode) rendering path
	var data []byte
	var format string
	if kittyOpts != nil && kittyOpts.PNG {
		format = "f=100"
		var b bytes.Buffer
		if err := png.Encode(&b, processed); err != nil {
			return "", fmt.Errorf("failed to encode png: %w", err)
		}
		data = b.Bytes()
	} else {
		format = "f=32"
		rgbaImg := image.NewRGBA(bounds)
		draw.Draw(rgbaImg, rgbaImg.Bounds(), processed, bounds.Min, draw.Src)
		data = rgbaImg.Pix
	}

	// Check for compression
	var compressed bool
	if kittyOpts != nil && kittyOpts.Compression {
		compressed = true
		var b bytes.Buffer
		w, err := zlib.NewWriterLevel(&b, zlib.BestSpeed)
		if err != nil {
			return "", fmt.Errorf("failed to create zlib writer: %w", err)
		}
		if _, err := w.Write(data); err != nil {
			return "", fmt.Errorf("failed to write to zlib writer: %w", err)
		}
		if err := w.Close(); err != nil {
			return "", fmt.Errorf("failed to close zlib writer: %w", err)
		}
		data = b.Bytes()
	}

	// If no dimensions specified, auto-detect terminal size
	if opts.Width == 0 && opts.Height == 0 && opts.ScaleMode == ScaleFit {
		if termWidth, termHeight, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			srcW := float64(pixelWidth)
			srcH := float64(pixelHeight)
			termPixelW := float64(termWidth * fontW)
			termPixelH := float64(termHeight * fontH)
			ratioW := termPixelW / srcW
			ratioH := termPixelH / srcH
			ratio := min(ratioW, ratioH)
			cols = int((srcW * ratio) / float64(fontW))
			rows = int((srcH * ratio) / float64(fontH))
		}
	}

	// Build control data
	var control string
	var transferType string
	if kittyOpts != nil && kittyOpts.TempFile {
		transferType = ",t=t"
	}

	imageIDStr := fmt.Sprintf("i=%d", imageID)
	if kittyOpts != nil && kittyOpts.ImageNum > 0 {
		imageIDStr = fmt.Sprintf("I=%d", kittyOpts.ImageNum)
	}

	if opts.Virtual {
		control = fmt.Sprintf("a=T,%s,%s,s=%d,v=%d,q=2%s",
			format, imageIDStr, pixelWidth, pixelHeight, transferType)
	} else {
		control = fmt.Sprintf("a=T,%s,%s,s=%d,v=%d,c=%d,r=%d,q=2%s",
			format, imageIDStr, pixelWidth, pixelHeight, cols, rows, transferType)
	}

	if opts.ZIndex > 0 {
		control += fmt.Sprintf(",z=%d", opts.ZIndex)
	}
	if compressed {
		control += ",o=z"
	}
	if opts.Virtual {
		control += ",U=1"
	}

	// Send the image data in chunks
	first := true
	var encodedChunks []string
	if len(data) > r.chunkSize*4 {
		encodedChunks = ParallelBase64Encode(data, r.chunkSize)
	} else {
		encodedChunks = ChunkedBase64Encode(data, r.chunkSize)
	}

	for i, encodedChunk := range encodedChunks {
		var chunkSequence string
		if first {
			first = false
			if len(encodedChunks) > 1 {
				chunkSequence = fmt.Sprintf("\x1b_G%s,m=1;%s\x1b\\", control, encodedChunk)
			} else {
				chunkSequence = fmt.Sprintf("\x1b_G%s;%s\x1b\\", control, encodedChunk)
			}
		} else {
			if i < len(encodedChunks)-1 {
				chunkSequence = fmt.Sprintf("\x1b_Gm=1,q=2;%s\x1b\\", encodedChunk)
			} else {
				chunkSequence = fmt.Sprintf("\x1b_Gm=0,q=2;%s\x1b\\", encodedChunk)
			}
		}
		if inTmux() {
			chunkSequence = wrapTmuxPassthrough(chunkSequence)
		}
		output.WriteString(chunkSequence)
	}

	// Handle non-unicode Kitty options
	if kittyOpts != nil {
		// Handle animation after image transfer
		if kittyOpts.Animation != nil && len(kittyOpts.Animation.ImageIDs) > 0 {
			// TODO: Animation is handled separately after all images are transferred
			// This is just to validate the option structure
		}

		// Handle positioning after image transfer
		if kittyOpts.Position != nil {
			// TODO: Positioning is handled separately via PlaceImage method
			// This is just to validate the option structure
		}
	}

	r.lastID = imageID
	r.lastNumbered = 0
	if kittyOpts != nil && kittyOpts.ImageNum > 0 {
		r.lastNumbered = uint32(kittyOpts.ImageNum)
	}
	return output.String(), nil
}

// Print outputs the image directly to stdout
func (r *KittyRenderer) Print(img image.Image, opts RenderOptions) error {
	kittyOpts := opts.KittyOpts

	// Check if we should use file transfer optimization
	if kittyOpts != nil && kittyOpts.FileTransfer {
		// TODO: File transfer would require knowing the source file path
		// This is best handled at a higher level in the Image API
		// For now, fall back to regular rendering
	}

	output, err := r.Render(img, opts)
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, output)

	// Handle post-render operations
	if err == nil && kittyOpts != nil {
		// Handle positioning if specified
		if kittyOpts.Position != nil {
			imageID := fmt.Sprintf("%d", r.lastID)
			err = r.PlaceImage(imageID, kittyOpts.Position.X,
				kittyOpts.Position.Y, kittyOpts.Position.ZIndex)
		}

		// Handle animation if specified
		if kittyOpts.Animation != nil && len(kittyOpts.Animation.ImageIDs) > 0 {
			err = r.AnimateImages(kittyOpts.Animation.ImageIDs,
				kittyOpts.Animation.DelayMs, kittyOpts.Animation.Loops)
		}
	}

	return err
}

// Clear removes the image from the terminal
func (r *KittyRenderer) Clear(opts ClearOptions) error {
	output := r.clearSequence(opts)
	if output == "" {
		return nil
	}
	_, err := io.WriteString(os.Stdout, output)
	return err
}

// clearSequence builds the delete command for Clear. Unless opts.All is set it
// only targets one image, and returns "" when this renderer has not rendered
// an image, so other images are left alone.
func (r *KittyRenderer) clearSequence(opts ClearOptions) string {
	var control string

	switch {
	case opts.All:
		control = "a=d"
	case opts.ImageID != "":
		control = fmt.Sprintf("a=d,d=i,i=%s", opts.ImageID)
	case r.lastNumbered > 0:
		control = fmt.Sprintf("a=d,d=n,I=%d", r.lastNumbered)
	case r.lastID > 0:
		control = fmt.Sprintf("a=d,d=i,i=%d", r.lastID)
	default:
		return ""
	}

	output := fmt.Sprintf("\x1b_G%s\x1b\\", control)
	if inTmux() {
		output = wrapTmuxPassthrough(output)
	}
	return output
}

// generateUnicodePlaceholders generates Unicode placeholders for virtual images
func (r *KittyRenderer) generateUnicodePlaceholders(imageID uint32, cols, rows int) string {
	if cols <= 0 || rows <= 0 {
		return ""
	}

	// Create placeholder area using the existing functions
	area := CreatePlaceholderArea(imageID, uint16(rows), uint16(cols))

	// Render with proper image ID color encoding
	return RenderPlaceholderAreaWithImageID(area, imageID)
}

// AnimateImages creates an animation sequence from a list of image IDs
func (r *KittyRenderer) AnimateImages(imageIDs []string, delayMs int, loops int) error {
	if len(imageIDs) == 0 {
		return fmt.Errorf("no image IDs provided for animation")
	}

	// Build animation control sequence
	control := fmt.Sprintf("a=a,i=%s,d=%d,l=%d",
		strings.Join(imageIDs, ":"), delayMs, loops)

	output := fmt.Sprintf("\x1b_G%s,q=1\x1b\\", control)
	if inTmux() {
		output = wrapTmuxPassthrough(output)
	}
	_, err := io.WriteString(os.Stdout, output)
	return err
}

// PlaceImage positions a previously transferred virtual image at specific coordinates using Unicode placeholders
func (r *KittyRenderer) PlaceImage(imageID string, xCells, yCells, zIndex int) error {
	return r.PlaceImageWithSize(imageID, xCells, yCells, zIndex, 20, 10) // Default size
}

// PlaceImageWithSize positions a virtual image with specific dimensions in character cells.
// This function moves the cursor to the specified position and renders the placeholders there.
// The cursor will end up after the last placeholder (not restored to original position)
// to allow proper content flow and scrolling.
func (r *KittyRenderer) PlaceImageWithSize(imageID string, xCells, yCells, zIndex, widthCells, heightCells int) error {
	if imageID == "" {
		return fmt.Errorf("image ID is required for placement")
	}

	// Convert imageID string to uint32 for placeholder generation
	var imgID uint32
	if _, err := fmt.Sscanf(imageID, "%d", &imgID); err != nil {
		return fmt.Errorf("invalid image ID format: %w", err)
	}

	var output strings.Builder

	// Render each row at an explicit absolute cursor position to avoid terminal-
	// specific newline behavior from shifting rows back to column 1.
	output.WriteString(renderAnchoredPlaceholderArea(imgID, xCells, yCells, widthCells, heightCells))

	_, err := io.WriteString(os.Stdout, output.String())
	return err
}

// renderAnchoredPlaceholderArea emits each placeholder row with an absolute
// cursor address instead of newlines so row alignment is stable across
// terminals with different LF/CR handling.
func renderAnchoredPlaceholderArea(imageID uint32, xCells, yCells, widthCells, heightCells int) string {
	if widthCells <= 0 || heightCells <= 0 {
		return ""
	}

	idExtra := byte(imageID >> 24)
	colorStart := placeholderColorStart(imageID)

	var builder strings.Builder
	for rowIdx := range heightCells {
		builder.WriteString(fmt.Sprintf("\x1b[%d;%dH", yCells+rowIdx+1, xCells+1))
		builder.WriteString(colorStart)
		writeInheritedPlaceholderRow(&builder, CreatePlaceholder(uint16(rowIdx), 0, idExtra), widthCells)
		builder.WriteString("\x1b[39m")
	}
	return builder.String()
}

// SendFile optimizes transfer by sending file path instead of data when possible
func (r *KittyRenderer) SendFile(filePath string, opts RenderOptions) error {
	if filePath == "" {
		return fmt.Errorf("file path is required")
	}

	// Generate unique image ID using atomic counter
	imageID := atomic.AddUint32(&globalKittyImageID, 1)
	r.lastID = imageID
	r.lastNumbered = 0

	// Build control parameters for file transfer (with quiet mode)
	control := fmt.Sprintf("a=T,f=100,t=f,i=%d,q=1", imageID)

	// Add z-index if specified
	if opts.ZIndex > 0 {
		control += fmt.Sprintf(",z=%d", opts.ZIndex)
	}

	// Add virtual placement if specified
	if opts.Virtual {
		control += ",U=1"
	}

	// Encode file path
	encodedPath := Base64Encode([]byte(filePath))

	// Build the escape sequence (quiet mode already included in control)
	output := fmt.Sprintf("\x1b_G%s;%s\x1b\\", control, encodedPath)
	if inTmux() {
		output = wrapTmuxPassthrough(output)
	}
	_, err := io.WriteString(os.Stdout, output)
	return err
}

// kittyDeleteImageSequence deletes one image's placements and frees its data
// (d=I). q=2 suppresses the terminal's reply so it cannot reach a host TUI's
// input.
func kittyDeleteImageSequence(imageID uint32) string {
	output := fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", imageID)
	if inTmux() {
		output = wrapTmuxPassthrough(output)
	}
	return output
}

// ClearVirtualImage explicitly deletes a virtual image by ID
func (r *KittyRenderer) ClearVirtualImage(imageID string) error {
	if imageID == "" {
		return fmt.Errorf("image ID is required for virtual image clearing")
	}

	// Build delete control sequence specifically for virtual images
	control := fmt.Sprintf("a=d,d=i,i=%s", imageID)
	output := fmt.Sprintf("\x1b_G%s,q=1\x1b\\", control)
	if inTmux() {
		output = wrapTmuxPassthrough(output)
	}

	_, err := io.WriteString(os.Stdout, output)
	return err
}

// Unicode placeholder character - using U+10EEEE as suggested by Kitty maintainer
const PLACEHOLDER_CHAR = "\U0010EEEE"

// Official Kitty diacriticals array (297 characters) from the Kitty graphics protocol specification
// This is the complete set of combining diacritical marks used by Kitty for encoding row/column positions
var kittyDiacritics = []rune{
	0x0305, 0x030D, 0x030E, 0x0310, 0x0312, 0x033D, 0x033E, 0x033F, 0x0346, 0x034A,
	0x034B, 0x034C, 0x0350, 0x0351, 0x0352, 0x0357, 0x035B, 0x0363, 0x0364, 0x0365,
	0x0366, 0x0367, 0x0368, 0x0369, 0x036A, 0x036B, 0x036C, 0x036D, 0x036E, 0x036F,
	0x0483, 0x0484, 0x0485, 0x0486, 0x0487, 0x0592, 0x0593, 0x0594, 0x0595, 0x0597,
	0x0598, 0x0599, 0x059C, 0x059D, 0x059E, 0x059F, 0x05A0, 0x05A1, 0x05A8, 0x05A9,
	0x05AB, 0x05AC, 0x05AF, 0x05C4, 0x0610, 0x0611, 0x0612, 0x0613, 0x0614, 0x0615,
	0x0616, 0x0617, 0x0653, 0x0654, 0x0657, 0x0658, 0x0659, 0x065A, 0x065B, 0x065D,
	0x065E, 0x06D6, 0x06D7, 0x06D8, 0x06D9, 0x06DA, 0x06DB, 0x06DC, 0x06DF, 0x06E0,
	0x06E1, 0x06E2, 0x06E4, 0x06E7, 0x06E8, 0x06EB, 0x06EC, 0x0730, 0x0732, 0x0733,
	0x0735, 0x0736, 0x073A, 0x073D, 0x073F, 0x0741, 0x0743, 0x0745, 0x0747, 0x0749,
	0x074A, 0x07EB, 0x07EC, 0x07ED, 0x07EE, 0x07EF, 0x07F0, 0x07F1, 0x07F2, 0x07F3,
	0x0816, 0x0817, 0x0818, 0x0819, 0x081B, 0x081C, 0x081D, 0x081E, 0x081F, 0x0820,
	0x0821, 0x0822, 0x0823, 0x0825, 0x0826, 0x0827, 0x0829, 0x082A, 0x082B, 0x082C,
	0x082D, 0x0951, 0x0952, 0x0953, 0x0954, 0x0F82, 0x0F83, 0x0F86, 0x0F87, 0x135D,
	0x135E, 0x135F, 0x17DD, 0x193A, 0x1A17, 0x1A75, 0x1A76, 0x1A77, 0x1A78, 0x1A79,
	0x1A7A, 0x1A7B, 0x1A7C, 0x1AB0, 0x1AB1, 0x1AB2, 0x1AB3, 0x1AB4, 0x1AB5, 0x1AB6,
	0x1AB7, 0x1AB8, 0x1AB9, 0x1ABA, 0x1ABB, 0x1ABC, 0x1ABD, 0x1B6B, 0x1B6C, 0x1B6D,
	0x1B6E, 0x1B6F, 0x1B70, 0x1B71, 0x1B72, 0x1B73, 0x1CD0, 0x1CD1, 0x1CD2, 0x1CD4,
	0x1CD5, 0x1CD6, 0x1CD7, 0x1CD8, 0x1CD9, 0x1CDA, 0x1CDB, 0x1CDC, 0x1CDD, 0x1CDE,
	0x1CDF, 0x1CE0, 0x1CE2, 0x1CE3, 0x1CE4, 0x1CE5, 0x1CE6, 0x1CE7, 0x1CE8, 0x1CED,
	0x1CF4, 0x1CF8, 0x1CF9, 0x1DC0, 0x1DC1, 0x1DC2, 0x1DC3, 0x1DC4, 0x1DC5, 0x1DC6,
	0x1DC7, 0x1DC8, 0x1DC9, 0x1DCA, 0x1DCB, 0x1DCC, 0x1DCD, 0x1DCE, 0x1DCF, 0x1DD0,
	0x1DD1, 0x1DD2, 0x1DD3, 0x1DD4, 0x1DD5, 0x1DD6, 0x1DD7, 0x1DD8, 0x1DD9, 0x1DDA,
	0x1DDB, 0x1DDC, 0x1DDD, 0x1DDE, 0x1DDF, 0x1DE0, 0x1DE1, 0x1DE2, 0x1DE3, 0x1DE4,
	0x1DE5, 0x1DE6, 0x1DE7, 0x1DE8, 0x1DE9, 0x1DEA, 0x1DEB, 0x1DEC, 0x1DED, 0x1DEE,
	0x1DEF, 0x1DF0, 0x1DF1, 0x1DF2, 0x1DF3, 0x1DF4, 0x1DF5, 0x1DFB, 0x1DFC, 0x1DFD,
	0x1DFE, 0x1DFF, 0x20D0, 0x20D1, 0x20D2, 0x20D3, 0x20D4, 0x20D5, 0x20D6, 0x20D7,
	0x20D8, 0x20D9, 0x20DA, 0x20DB, 0x20DC, 0x20E1, 0x20E5, 0x20E6, 0x20E7, 0x20E8,
	0x20E9, 0x20EA, 0x20EB, 0x20EC, 0x20ED, 0x20EE, 0x20EF, 0x20F0, 0x2CEF, 0x2CF0,
	0x2CF1, 0x2D7F, 0x2DE0, 0x2DE1, 0x2DE2, 0x2DE3, 0x2DE4, 0x2DE5, 0x2DE6, 0x2DE7,
	0x2DE8, 0x2DE9, 0x2DEA, 0x2DEB, 0x2DEC, 0x2DED, 0x2DEE, 0x2DEF, 0x2DF0, 0x2DF1,
	0x2DF2, 0x2DF3, 0x2DF4, 0x2DF5, 0x2DF6, 0x2DF7, 0x2DF8, 0x2DF9, 0x2DFA, 0x2DFB,
	0x2DFC, 0x2DFD, 0x2DFE, 0x2DFF, 0x302A, 0x302B, 0x302C, 0x302D, 0x3099, 0x309A,
	0xA66F, 0xA674, 0xA675, 0xA676, 0xA677, 0xA678, 0xA679, 0xA67A, 0xA67B, 0xA67C,
	0xA67D, 0xA69E, 0xA69F, 0xA6F0, 0xA6F1, 0xA806, 0xA8C4, 0xA8E0, 0xA8E1, 0xA8E2,
	0xA8E3, 0xA8E4, 0xA8E5, 0xA8E6, 0xA8E7, 0xA8E8, 0xA8E9, 0xA8EA, 0xA8EB, 0xA8EC,
	0xA8ED, 0xA8EE, 0xA8EF, 0xA8F0, 0xA8F1, 0xAAB0, 0xAAB2, 0xAAB3, 0xAAB4, 0xAAB7,
	0xAAB8, 0xAABE, 0xAABF, 0xAAC1, 0xAAEC, 0xAAED, 0xAAF6, 0xABE5, 0xABE8, 0xABED,
	0xFB1E, 0xFE00, 0xFE01, 0xFE02, 0xFE03, 0xFE04, 0xFE05, 0xFE06, 0xFE07, 0xFE08,
	0xFE09, 0xFE0A, 0xFE0B, 0xFE0C, 0xFE0D, 0xFE0E, 0xFE0F, 0xFE20, 0xFE21, 0xFE22,
	0xFE23, 0xFE24, 0xFE25, 0xFE26, 0xFE27, 0xFE28, 0xFE29, 0xFE2A, 0xFE2B, 0xFE2C,
	0xFE2D, 0xFE2E, 0xFE2F, 0x101FD, 0x102E0, 0x10376, 0x10377, 0x10378, 0x10379,
	0x1037A, 0x10A0D, 0x10A0F, 0x10A38, 0x10A39, 0x10A3A, 0x10A3F, 0x10AE5, 0x10AE6,
	0x11001, 0x11038, 0x11039, 0x1103A, 0x1103B, 0x1103C, 0x1103D, 0x1103E, 0x1103F,
	0x11040, 0x11041, 0x11042, 0x11043, 0x11044, 0x11045, 0x11046, 0x1107F, 0x110B3,
	0x110B4, 0x110B5, 0x110B6, 0x110B9, 0x110BA, 0x11100, 0x11101, 0x11102, 0x11127,
	0x11128, 0x11129, 0x1112A, 0x1112B, 0x1112D, 0x1112E, 0x1112F, 0x11130, 0x11131,
	0x11132, 0x11133, 0x11134, 0x11173, 0x11180, 0x11181, 0x111B6, 0x111B7, 0x111B8,
	0x111B9, 0x111BA, 0x111BB, 0x111BC, 0x111BD, 0x111BE, 0x111CA, 0x111CB, 0x111CC,
	0x1122F, 0x11230, 0x11231, 0x11234, 0x11236, 0x11237, 0x1123E, 0x112DF, 0x112E3,
	0x112E4, 0x112E5, 0x112E6, 0x112E7, 0x112E8, 0x112E9, 0x112EA, 0x11300, 0x11301,
	0x1133C, 0x1133E, 0x11340, 0x11366, 0x11367, 0x11368, 0x11369, 0x1136A, 0x1136B,
	0x1136C, 0x11370, 0x11371, 0x11372, 0x11373, 0x11374, 0x11438, 0x11439, 0x1143A,
	0x1143B, 0x1143C, 0x1143D, 0x1143E, 0x1143F, 0x11442, 0x11443, 0x11444, 0x11446,
	0x114B3, 0x114B4, 0x114B5, 0x114B6, 0x114B7, 0x114B8, 0x114BA, 0x114BF, 0x114C0,
	0x114C2, 0x114C3, 0x115B2, 0x115B3, 0x115B4, 0x115B5, 0x115BC, 0x115BD, 0x115BF,
	0x115C0, 0x115DC, 0x115DD, 0x11633, 0x11634, 0x11635, 0x11636, 0x11637, 0x11638,
	0x11639, 0x1163A, 0x1163D, 0x1163F, 0x11640, 0x116AB, 0x116AD, 0x116B0, 0x116B1,
	0x116B2, 0x116B3, 0x116B4, 0x116B5, 0x116B7, 0x1171D, 0x1171E, 0x1171F, 0x11722,
	0x11723, 0x11724, 0x11725, 0x11727, 0x11728, 0x11729, 0x1172A, 0x1172B, 0x11C30,
	0x11C31, 0x11C32, 0x11C33, 0x11C34, 0x11C35, 0x11C36, 0x11C38, 0x11C39, 0x11C3A,
	0x11C3B, 0x11C3C, 0x11C3D, 0x11C3F, 0x11C92, 0x11C93, 0x11C94, 0x11C95, 0x11C96,
	0x11C97, 0x11C98, 0x11C99, 0x11C9A, 0x11C9B, 0x11C9C, 0x11C9D, 0x11C9E, 0x11C9F,
	0x11CA0, 0x11CA1, 0x11CA2, 0x11CA3, 0x11CA4, 0x11CA5, 0x11CA6, 0x11CA7, 0x11CAA,
	0x11CAB, 0x11CAC, 0x11CAD, 0x11CAE, 0x11CAF, 0x11CB0, 0x11CB2, 0x11CB3, 0x11CB5,
	0x11CB6, 0x16AF0, 0x16AF1, 0x16AF2, 0x16AF3, 0x16AF4, 0x16B30, 0x16B31, 0x16B32,
	0x16B33, 0x16B34, 0x16B35, 0x16B36, 0x1BC9D, 0x1BC9E, 0x1D167, 0x1D168, 0x1D169,
	0x1D17B, 0x1D17C, 0x1D17D, 0x1D17E, 0x1D17F, 0x1D180, 0x1D181, 0x1D182, 0x1D185,
	0x1D186, 0x1D187, 0x1D188, 0x1D189, 0x1D18A, 0x1D18B, 0x1D1AA, 0x1D1AB, 0x1D1AC,
	0x1D1AD, 0x1D242, 0x1D243, 0x1D244, 0x1E000, 0x1E001, 0x1E002, 0x1E003, 0x1E004,
	0x1E005, 0x1E006, 0x1E008, 0x1E009, 0x1E00A, 0x1E00B, 0x1E00C, 0x1E00D, 0x1E00E,
	0x1E00F, 0x1E010, 0x1E011, 0x1E012, 0x1E013, 0x1E014, 0x1E015, 0x1E016, 0x1E017,
	0x1E018, 0x1E01B, 0x1E01C, 0x1E01D, 0x1E01E, 0x1E01F, 0x1E020, 0x1E021, 0x1E023,
	0x1E024, 0x1E026, 0x1E027, 0x1E028, 0x1E029, 0x1E02A, 0x1E8D0, 0x1E8D1, 0x1E8D2,
	0x1E8D3, 0x1E8D4, 0x1E8D5, 0x1E8D6,
}

// diacritic returns the diacritic character for a given position
func diacritic(pos uint16) rune {
	if pos >= uint16(len(kittyDiacritics)) {
		return kittyDiacritics[0] // fallback to first diacritic for overflow
	}
	return kittyDiacritics[pos]
}

// CreatePlaceholder generates a Unicode placeholder for the given image position.
// Kitty placeholder encoding uses row, column, and extra-id diacritics.
func CreatePlaceholder(row, column uint16, idExtra byte) string {
	var builder strings.Builder

	// Add the placeholder character
	builder.WriteString(PLACEHOLDER_CHAR)

	// Add diacritical marks for row and column
	builder.WriteRune(diacritic(row))
	builder.WriteRune(diacritic(column))
	builder.WriteRune(diacritic(uint16(idExtra)))

	return builder.String()
}

// CreatePlaceholderArea generates a grid of placeholders for an image
func CreatePlaceholderArea(imageID uint32, rows, columns uint16) [][]string {
	idExtra := byte(imageID >> 24)
	area := make([][]string, rows)
	for row := range rows {
		area[row] = make([]string, columns)
		for column := range columns {
			area[row][column] = CreatePlaceholder(row, column, idExtra)
		}
	}
	return area
}

func placeholderColorStart(imageID uint32) string {
	r := (imageID >> 16) & 0xFF
	g := (imageID >> 8) & 0xFF
	b := imageID & 0xFF
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r, g, b)
}

func writeInheritedPlaceholderRow(builder *strings.Builder, firstPlaceholder string, width int) {
	if width <= 0 {
		return
	}

	builder.WriteString(firstPlaceholder)
	for colIdx := 1; colIdx < width; colIdx++ {
		builder.WriteString(PLACEHOLDER_CHAR)
	}
}

// RenderPlaceholderAreaWithImageID converts a placeholder area to a string with proper positioning.
// The placeholders are rendered inline at the current cursor position and will scroll with content.
// NOTE: We intentionally do NOT save/restore cursor position - the placeholders ARE the content
// and should remain where they are rendered for proper scrolling behavior.
func RenderPlaceholderAreaWithImageID(area [][]string, imageID uint32) string {
	var builder strings.Builder

	// Encode ID in truecolor RGB: (R<<16 | G<<8 | B) == imageID&0xFFFFFF.
	// Using 38;2 avoids palette-index ambiguity from 38;5 in terminals.
	colorStart := placeholderColorStart(imageID)

	// Set foreground color to encode image ID
	builder.WriteString(colorStart)

	// Render each row
	for rowIdx, row := range area {
		if len(row) > 0 {
			// Use inherited row/column/id diacritics after the first placeholder
			// to match Kitty Unicode rendering behavior across terminals.
			writeInheritedPlaceholderRow(&builder, row[0], len(row))
		}
		// After each row (except last), reset color, newline, then restore color
		// This ensures proper color handling across line boundaries
		if rowIdx < len(area)-1 {
			builder.WriteString("\x1b[39m\n")
			builder.WriteString(colorStart)
		}
	}

	// Reset foreground color at the end
	builder.WriteString("\x1b[39m")

	return builder.String()
}

/* old utils */

var ErrEmptyResponse = fmt.Errorf("empty response")

type KittyResponse struct {
	ID      string
	Message string
}

func parseResponse(in []byte) (*KittyResponse, error) {
	if len(in) == 0 {
		return nil, ErrEmptyResponse
	}
	var resp KittyResponse
	in = bytes.Trim(in, "\x00")
	in = bytes.TrimSuffix(in, []byte("\x1b\\"))
	in = bytes.TrimPrefix(in, []byte("\x1b_G"))
	for field := range bytes.SplitSeq(in, []byte(";")) {
		kv := bytes.Split(field, []byte("="))
		if len(kv) != 2 {
			resp.Message = string(field)
			continue
		}
		switch string(kv[0]) {
		case "i":
			resp.ID = string(kv[1])
		default:
			return nil, fmt.Errorf("unknown field: %s", string(kv[0]))
		}
	}
	return &resp, nil
}

/* DETECTION FUNCTIONS */

// DetectKittyFromEnvironment checks environment variables for Kitty indicators
func DetectKittyFromEnvironment() bool {
	// Check primary Kitty indicators
	if os.Getenv("KITTY_WINDOW_ID") != "" {
		return true
	}

	// Check for specific terminals that support Kitty protocol
	termProgram := os.Getenv("TERM_PROGRAM")
	switch termProgram {
	case "ghostty":
		return true
	case "WezTerm":
		return true
	case "rio":
		return true
	}

	// Check TERM variable for Kitty
	term := strings.ToLower(os.Getenv("TERM"))
	if strings.Contains(term, "kitty") {
		return true
	}

	// Check WezTerm specific environment variable
	if os.Getenv("WEZTERM_EXECUTABLE") != "" {
		return true
	}

	// When in tmux, check for outer terminal hints
	if inTmux() {
		// Check for Ghostty resources directory (strong indicator)
		if os.Getenv("GHOSTTY_RESOURCES_DIR") != "" {
			return true
		}

		// Check for WezTerm executable (strong indicator)
		if os.Getenv("WEZTERM_EXECUTABLE") != "" {
			return true
		}
	}

	return false
}
