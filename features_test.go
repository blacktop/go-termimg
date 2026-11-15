package termimg

import (
	"image"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withBareTerminal removes every environment hint and any detection result,
// so the package knows nothing about the terminal.
func withBareTerminal(t *testing.T) {
	t.Helper()

	withoutTmux(t)
	for _, name := range []string{
		"TERMIMG_BYPASS_DETECTION", "KITTY_WINDOW_ID", "GHOSTTY_RESOURCES_DIR",
		"WEZTERM_EXECUTABLE", "LC_TERMINAL", "ITERM_SESSION_ID", "TERM_SESSION_ID",
		"XTERM_VERSION", "COLORTERM",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("TERM", "dumb")

	resetKnownFeatures()
	t.Cleanup(resetKnownFeatures)
}

func resetKnownFeatures() {
	featuresMu.Lock()
	suppliedFeatures = nil
	featuresMu.Unlock()
	ClearFeatureCache()
}

func detectionRan() bool {
	featuresMu.Lock()
	defer featuresMu.Unlock()
	return cachedFeatures != nil
}

func TestRenderingNeverStartsDetection(t *testing.T) {
	withBareTerminal(t)

	assert.Equal(t, Halfblocks, DetectProtocol(), "Auto falls back to Halfblocks when nothing is known")
	assert.False(t, KittySupported())
	assert.False(t, SixelSupported())
	assert.False(t, ITerm2Supported())

	img := New(image.NewRGBA(image.Rect(0, 0, 8, 8))).Width(2).Height(1)
	output, err := img.Render()
	require.NoError(t, err)
	assert.NotContains(t, output, "\x1b_G", "an unknown terminal gets Halfblocks, not a graphics protocol")

	_, err = NewImageWidget(img).SetSize(2, 1).Render()
	require.NoError(t, err)
	outcome := NewStatefulImageWidget(img).RenderInto(4, 2)
	require.NoError(t, outcome.Err)

	assert.False(t, detectionRan(), "only QueryTerminalFeatures may detect")

	QueryTerminalFeatures()
	assert.True(t, detectionRan())
}

func TestPassiveFeaturesUseEnvironmentHints(t *testing.T) {
	withBareTerminal(t)
	t.Setenv("KITTY_WINDOW_ID", "1")

	assert.Equal(t, Kitty, DetectProtocol())
	assert.False(t, detectionRan(), "an environment hint is not a detection")
}

func TestExplicitProtocolIsHonoredWithoutDetection(t *testing.T) {
	withBareTerminal(t)

	output, err := New(image.NewRGBA(image.Rect(0, 0, 8, 8))).Protocol(Kitty).Width(2).Height(1).Render()
	require.NoError(t, err)
	assert.Contains(t, output, "\x1b_Ga=T")
	assert.False(t, detectionRan())
}

func TestSetTerminalFeaturesIsConfigurationNotCache(t *testing.T) {
	withBareTerminal(t)

	before := featureGeneration.Load()
	supplied := TerminalFeatures{KittyGraphics: true, FontWidth: 10, FontHeight: 20, WindowCols: 80, WindowRows: 24}
	require.NoError(t, SetTerminalFeatures(supplied))
	assert.Greater(t, featureGeneration.Load(), before, "supplying features invalidates resolved renderers")

	supplied.KittyGraphics = false
	queried := QueryTerminalFeatures()
	assert.True(t, queried.KittyGraphics, "the snapshot is copied when supplied")
	assert.Equal(t, 10, queried.FontWidth)
	assert.Equal(t, 20, queried.FontHeight)
	assert.False(t, detectionRan(), "QueryTerminalFeatures must not detect once features are supplied")

	queried.KittyGraphics = false
	queried.FontWidth = 1
	assert.True(t, KittySupported(), "a returned copy cannot change the configuration")
	assert.Equal(t, 10, QueryTerminalFeatures().FontWidth)

	ClearFeatureCache()
	assert.Equal(t, Kitty, DetectProtocol(), "clearing the cache keeps supplied features")
	assert.False(t, detectionRan())

	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	ClearFeatureCache()
	assert.Equal(t, Kitty, DetectProtocol(), "supplied features take precedence over the bypass variable")

	output, err := New(image.NewRGBA(image.Rect(0, 0, 8, 8))).Width(2).Height(1).Render()
	require.NoError(t, err)
	assert.Contains(t, output, "\x1b_Ga=T", "Auto resolves from the supplied features")
}

func TestSetTerminalFeaturesReplacesAStaleAutoRenderer(t *testing.T) {
	withBareTerminal(t)

	img := New(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	fallback, err := img.GetRenderer()
	require.NoError(t, err)
	require.Equal(t, Halfblocks, fallback.Protocol())

	require.NoError(t, SetTerminalFeatures(TerminalFeatures{KittyGraphics: true}))
	upgraded, err := img.GetRenderer()
	require.NoError(t, err)
	assert.Equal(t, Kitty, upgraded.Protocol())
}

func TestSetTerminalFeaturesValidates(t *testing.T) {
	withBareTerminal(t)

	invalid := map[string]TerminalFeatures{
		"negative cell width":  {FontWidth: -1, FontHeight: 16},
		"negative cell height": {FontWidth: 8, FontHeight: -16},
		"cell width only":      {FontWidth: 8},
		"cell height only":     {FontHeight: 16},
		"negative columns":     {WindowCols: -1},
		"negative rows":        {WindowRows: -1},
	}
	for name, features := range invalid {
		t.Run(name, func(t *testing.T) {
			require.Error(t, SetTerminalFeatures(features))
			assert.Equal(t, Halfblocks, DetectProtocol(), "a rejected snapshot must not be installed")
		})
	}

	require.NoError(t, SetTerminalFeatures(TerminalFeatures{SixelGraphics: true}))
	defaulted := QueryTerminalFeatures()
	assert.Positive(t, defaulted.FontWidth, "an unset cell size gets the default")
	assert.Positive(t, defaulted.FontHeight)
}
