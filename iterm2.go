package termimg

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

const ITERM2_CHUNK_SIZE = 0x40000 // 256KB chunk size for iTerm2 multipart images

// ITerm2Options contains iTerm2-specific rendering options
type ITerm2Options struct {
	PreserveAspectRatio bool
	Inline              bool
}

// ITerm2Renderer implements the Renderer interface for iTerm2 inline images protocol
type ITerm2Renderer struct{}

// Protocol returns the protocol type
func (r *ITerm2Renderer) Protocol() Protocol {
	return ITerm2
}

// Render generates the escape sequence for displaying the image
func (r *ITerm2Renderer) Render(img image.Image, opts RenderOptions) (string, error) {
	// Process the image (resize, dither, etc.)
	processed, err := processImage(img, opts)
	if err != nil {
		return "", fmt.Errorf("failed to process image: %w", err)
	}

	// Encode image to JPEG format
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, processed, nil); err != nil {
		return "", fmt.Errorf("failed to encode image: %w", err)
	}

	// Calculate dimensions
	bounds := processed.Bounds()
	pixelWidth := bounds.Dx()
	pixelHeight := bounds.Dy()

	data := buf.Bytes()

	// Calculate character dimensions for ECH clearing using cached font size
	var charWidth, charHeight int
	if opts.Width > 0 {
		charWidth = opts.Width
	} else {
		// Estimate character width from pixels using cached font size
		fontW := opts.features.FontWidth
		if fontW > 0 {
			charWidth = (pixelWidth + fontW - 1) / fontW // Round up
		} else {
			charWidth = (pixelWidth + 7) / 8 // Default 8px per char fallback
		}
	}

	if opts.Height > 0 {
		charHeight = opts.Height
	} else {
		// Estimate character height from pixels using cached font size
		fontH := opts.features.FontHeight
		if fontH > 0 {
			charHeight = (pixelHeight + fontH - 1) / fontH // Round up
		} else {
			charHeight = (pixelHeight + 15) / 16 // Default 16px per char fallback
		}
	}

	// Get tmux-aware escape sequences
	start, escape, end := getTmuxEscapeSequences()

	// Build ECH sequence to clear background characters before image placement
	var echSequence strings.Builder
	echSequence.WriteString(start)
	for i := 0; i < charHeight; i++ {
		// ECH: Erase Character - clear 'charWidth' characters on current line
		echSequence.WriteString(fmt.Sprintf("%s[%dX", escape, charWidth))
		if i < charHeight-1 {
			// CUD: Cursor Down - move to next line
			echSequence.WriteString(fmt.Sprintf("%s[1B", escape))
		}
	}
	// CUU: Cursor Up - move back to original position
	if charHeight > 0 {
		echSequence.WriteString(fmt.Sprintf("%s[%dA", escape, charHeight))
	}

	// Build the control parameters
	var params []string

	// Always include inline=1 and doNotMoveCursor=1 for proper rendering
	params = append(params, "inline=1")
	params = append(params, "doNotMoveCursor=1")

	// Add file size
	params = append(params, fmt.Sprintf("size=%d", len(data)))

	// Add pixel dimensions (not character cells)
	params = append(params, fmt.Sprintf("width=%dpx", pixelWidth))
	params = append(params, fmt.Sprintf("height=%dpx", pixelHeight))

	// Handle iTerm2-specific options
	if opts.ITerm2Opts != nil {
		if opts.ITerm2Opts.PreserveAspectRatio {
			params = append(params, "preserveAspectRatio=1")
		}
	}

	// Join parameters
	paramStr := strings.Join(params, ";")

	var imageSequence strings.Builder
	if len(data) > ITERM2_CHUNK_SIZE {
		// Write multipart file start
		imageSequence.WriteString(fmt.Sprintf("]1337;MultipartFile=%s:%s\x07",
			paramStr,
			Base64Encode(data[:ITERM2_CHUNK_SIZE]),
		))
		imageSequence.WriteString(escape)
		imageSequence.WriteString(end)

		// Write file parts
		for chunk := range slices.Chunk(data[ITERM2_CHUNK_SIZE:], ITERM2_CHUNK_SIZE) {
			imageSequence.WriteString(start)
			imageSequence.WriteString(fmt.Sprintf("]1337;FilePart:%s\x07",
				Base64Encode(chunk),
			))
			imageSequence.WriteString(escape)
			imageSequence.WriteString(end)
		}

		// Write file end
		imageSequence.WriteString(start)
		imageSequence.WriteString("]1337;FileEnd\x07")
		imageSequence.WriteString(escape)
		imageSequence.WriteString(end)
	} else {
		// Format: \033]1337;File=[parameters]:[base64 data]\007
		imageSequence.WriteString(fmt.Sprintf("%s]1337;File=%s:%s\x07", escape, paramStr, Base64Encode(data)))
	}

	if inTmux() {
		// Combine ECH clearing with image display and add end sequence
		return echSequence.String() + imageSequence.String() + end, nil
	}

	return imageSequence.String() + end, nil
}

// Print outputs the image directly to stdout
func (r *ITerm2Renderer) Print(img image.Image, opts RenderOptions) error {
	output, err := r.Render(img, opts)
	if err != nil {
		return err
	}

	_, err = io.WriteString(os.Stdout, output)
	return err
}

// Clear removes the image from the terminal
func (r *ITerm2Renderer) Clear(opts ClearOptions) error {
	// iTerm2 doesn't have a specific image clear command like Kitty
	// The best we can do is use terminal reset sequences or clear screen

	// Get tmux-aware escape sequences
	start, escape, end := getTmuxEscapeSequences()

	var clearSequence string
	if opts.All {
		// Clear the entire screen and scrollback buffer
		clearSequence = fmt.Sprintf("%s%s[2J%s[3J%s[H%s", start, escape, escape, escape, end)
	} else {
		// For individual image clearing, iTerm2 doesn't have a direct method
		// We can try to clear the current line and move cursor up
		clearSequence = fmt.Sprintf("%s%s[2K%s[1A%s[2K%s[1B%s", start, escape, escape, escape, escape, end)
	}

	_, err := io.WriteString(os.Stdout, clearSequence)
	return err
}

// createTransparentPNG creates a small transparent PNG for clearing
func (r *ITerm2Renderer) createTransparentPNG() ([]byte, error) {
	// Create a 1x1 transparent image
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	// Image is already transparent by default (zero values)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

/* DETECTION FUNCTIONS */

// DetectITerm2FromEnvironment checks environment variables for iTerm2 indicators
func DetectITerm2FromEnvironment() bool {
	// Check primary iTerm2 indicators
	if os.Getenv("TERM_PROGRAM") == "iTerm.app" {
		return true
	}

	// Check LC_TERMINAL for iTerm2
	lcTerminal := os.Getenv("LC_TERMINAL")
	if strings.Contains(strings.ToLower(lcTerminal), "iterm") {
		return true
	}

	// Check for iTerm2-specific session ID
	if os.Getenv("ITERM_SESSION_ID") != "" {
		return true
	}

	// Check TERM_SESSION_ID format (iTerm2 uses "w0t0p0:UUID" format)
	termSessionID := os.Getenv("TERM_SESSION_ID")
	if termSessionID != "" && strings.Contains(termSessionID, ":") && strings.HasPrefix(termSessionID, "w") {
		return true
	}

	return false
}

// GetITerm2CellSize uses OSC 1337 ReportCellSize to get font dimensions.
// Returns width and height in points, the pixels-per-point scale, and whether
// the query succeeded. It reads the reply from the terminal.
func GetITerm2CellSize() (float64, float64, float64, bool) {
	var width, height, scale float64
	// Send ReportCellSize query: ESC ] 1337 ; ReportCellSize BEL
	query := "\x1b]1337;ReportCellSize\x07"

	validator := func(response string) bool {
		var ok bool
		width, height, scale, ok = parseITerm2CellSize(response)
		return ok
	}

	success := queryITerm2(query, validator)
	return width, height, scale, success
}

// iterm2CellSizeInPixels converts a cell size in points to pixels. iTerm2
// lays out an inline image sized in px as px / (points * scale) cells.
func iterm2CellSizeInPixels(width, height, scale float64) (int, int) {
	return int(math.Round(width * scale)), int(math.Round(height * scale))
}

// parseITerm2CellSize parses an OSC 1337 ReportCellSize reply. iTerm2 reports
// height before width: ReportCellSize=height;width[;scale]. Older versions
// omit scale, which is then reported as 1.
func parseITerm2CellSize(response string) (width, height, scale float64, ok bool) {
	_, valuePart, found := strings.Cut(response, "1337;ReportCellSize=")
	if !found {
		return 0, 0, 0, false
	}
	// Without the terminator the reply may be cut short, which would drop the
	// scale or truncate a number.
	end := strings.IndexAny(valuePart, "\x1b\x07")
	if end < 0 {
		return 0, 0, 0, false
	}
	valuePart = valuePart[:end]

	values := strings.Split(valuePart, ";")
	if len(values) != 2 && len(values) != 3 {
		return 0, 0, 0, false
	}

	parsed := []float64{0, 0, 1}
	for i, value := range values {
		number, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
			return 0, 0, 0, false
		}
		parsed[i] = number
	}

	return parsed[1], parsed[0], parsed[2], true
}

// GetITerm2Variable asks iTerm2 for a session variable with OSC 1337
// ReportVariable. It reads the reply from the terminal.
func GetITerm2Variable(variable string) (string, bool) {
	// Use the generic query with a custom parser
	var value string
	// Send ReportVariable query: ESC ] 1337 ; ReportVariable=variable BEL
	query := fmt.Sprintf("\x1b]1337;ReportVariable=%s\x07", variable)

	validator := func(response string) bool {
		// iTerm2 responds with OSC 1337;ReportVariable=variable:value
		if strings.Contains(response, "1337") && strings.Contains(response, "ReportVariable=") {
			// Parse the response
			parts := strings.Split(response, "ReportVariable=")
			if len(parts) >= 2 {
				valuePart := parts[1]
				// Find the end of the value (before any escape sequence)
				if idx := strings.IndexAny(valuePart, "\x1b\x07"); idx > 0 {
					valuePart = valuePart[:idx]
				}
				bdata, err := base64.StdEncoding.DecodeString(valuePart)
				if err != nil {
					bdata, err = base64.StdEncoding.WithPadding(base64.StdPadding).DecodeString(valuePart)
					if err != nil {
						value = valuePart // Fallback to raw value if decoding fails
						return false      // Failed to decode base64
					}
				}
				value = string(bdata)
				return true
			}
		}
		return false
	}

	return value, queryITerm2(query, validator)
}

// queryITerm2 is a helper function that sends an iTerm2 query and checks for a response
func queryITerm2(query string, responseValidator func(string) bool) bool {
	// Skip query-based detection if we already know it's not iTerm2 from environment
	termProgram := os.Getenv("TERM_PROGRAM")
	if termProgram == "ghostty" || termProgram == "kitty" || termProgram == "alacritty" {
		return false
	}

	// Open controlling terminal directly to avoid visible output
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false // Can't open tty, fall back to env detection
	}
	defer tty.Close()

	// Check if we're in an interactive terminal
	if !term.IsTerminal(int(tty.Fd())) {
		return false
	}

	// Save terminal state and enter raw mode
	oldState, err := term.MakeRaw(int(tty.Fd()))
	if err != nil {
		return false
	}
	defer term.Restore(int(tty.Fd()), oldState)

	// Wrap for tmux passthrough if needed
	if inTmux() {
		query = wrapTmuxPassthrough(query)
	}

	// Send query to terminal device directly
	if _, err := tty.WriteString(query); err != nil {
		return false // Fail silently to avoid polluting output
	}

	// Read response with timeout
	responseChan := make(chan bool, 1)
	go func() {
		buf := make([]byte, 512)
		n, err := tty.Read(buf)
		if err == nil && n > 0 {
			response := string(buf[:n])
			responseChan <- responseValidator(response)
		} else {
			responseChan <- false
		}
	}()

	select {
	case result := <-responseChan:
		return result
	case <-time.After(50 * time.Millisecond):
		// Longer timeout to ensure we consume any delayed response
		// Try to read any remaining data to prevent it from appearing on stdout
		go func() {
			buf := make([]byte, 512)
			tty.Read(buf) // Consume any delayed response
		}()
		return false
	}
}
