package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blacktop/go-termimg"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func writeTestPNG(t *testing.T, path string) {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 4), B: 128, A: 255})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test image: %v", err)
	}
	if err := png.Encode(file, img); err != nil {
		t.Fatalf("encode test image: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close test image: %v", err)
	}
}

func TestViewKeepsHalfblocksImageInsideRightPanel(t *testing.T) {
	const width, height = 120, 40

	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	termimg.ClearFeatureCache()
	t.Cleanup(termimg.ClearFeatureCache)

	dir := t.TempDir()
	writeTestPNG(t, filepath.Join(dir, "image.png"))
	t.Chdir(dir)

	updated, _ := initialModel().Update(tea.WindowSizeMsg{Width: width, Height: height})
	gallery, ok := updated.(model)
	if !ok {
		t.Fatalf("Update returned %T, want model", updated)
	}
	lines := strings.Split(gallery.View(), "\n")

	if len(lines) > height {
		t.Errorf("view has %d lines, which scrolls the top of a %d-line screen away", len(lines), height)
	}
	if !strings.Contains(lines[0], "Gallery - 1 files") {
		t.Errorf("first line is %q, want the title bar", lines[0])
	}

	imageRows := 0
	for number, line := range lines {
		start := strings.IndexAny(line, "▀▄")
		if start < 0 {
			continue
		}
		imageRows++
		if column := lipgloss.Width(line[:start]); column < width/2 {
			t.Errorf("line %d draws the image at column %d, over the left panel", number+1, column)
		}
		if lineWidth := lipgloss.Width(line); lineWidth > width {
			t.Errorf("line %d is %d cells wide, wider than the %d-cell screen", number+1, lineWidth, width)
		}
	}
	if imageRows == 0 {
		t.Error("view contains no halfblock image rows")
	}
}

func TestViewOverlaysGraphicsProtocolImage(t *testing.T) {
	const width, height = 120, 40

	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	t.Setenv("TMUX", "")
	t.Setenv("TERM_PROGRAM", "")
	termimg.ClearFeatureCache()
	t.Cleanup(termimg.ClearFeatureCache)

	dir := t.TempDir()
	writeTestPNG(t, filepath.Join(dir, "image.png"))
	t.Chdir(dir)

	updated, _ := initialModel().Update(tea.WindowSizeMsg{Width: width, Height: height})
	gallery, ok := updated.(model)
	if !ok {
		t.Fatalf("Update returned %T, want model", updated)
	}
	view := gallery.View()

	if lines := strings.Count(view, "\n") + 1; lines > height {
		t.Errorf("view has %d lines, more than the %d-line screen", lines, height)
	}
	save := strings.Index(view, "\x1b[s")
	transmit := strings.Index(view, "\x1b_Ga=T")
	restore := strings.Index(view, "\x1b[u")
	if save < 0 || transmit < save || restore < transmit {
		t.Errorf("want cursor save, Kitty transmit, cursor restore in order; got offsets %d, %d, %d",
			save, transmit, restore)
	}
}
