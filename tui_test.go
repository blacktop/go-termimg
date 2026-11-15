package termimg

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImageWidgetRenderVirtualUsesInheritedPlaceholders(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	widget := NewImageWidget(New(img)).
		SetProtocol(Kitty).
		SetVirtual(true).
		SetSize(3, 2).
		SetPosition(4, 5)

	output, err := widget.RenderVirtual()
	require.NoError(t, err)
	require.NotZero(t, widget.imageID, "virtual render should capture the kitty image ID")

	assert.NotContains(t, output, "\x1b[s", "virtual render should not save cursor position")
	assert.NotContains(t, output, "\x1b[u", "virtual render should not restore cursor position")
	assert.Contains(t, output, "\x1b[6;5H")
	assert.Contains(t, output, "\x1b[7;5H")

	idExtra := byte(widget.imageID >> 24)
	for row := range 2 {
		assert.Contains(t, output, CreatePlaceholder(uint16(row), 0, idExtra)+PLACEHOLDER_CHAR+PLACEHOLDER_CHAR)
		assert.NotContains(t, output, CreatePlaceholder(uint16(row), 1, idExtra))
		assert.NotContains(t, output, CreatePlaceholder(uint16(row), 2, idExtra))
	}
}

// kittyDeleteCommand is the wire format a widget must emit to delete one image.
func kittyDeleteCommand(imageID uint32) string {
	return fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", imageID)
}

func TestImageWidgetClearOnlyDeletesItsOwnImage(t *testing.T) {
	withoutTmux(t)

	t.Run("widgets sharing an image", func(t *testing.T) {
		shared := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
		first := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)
		second := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)

		_, err := first.Render()
		require.NoError(t, err)
		_, err = second.Render()
		require.NoError(t, err)
		firstID, secondID := first.imageID, second.imageID
		require.NotZero(t, firstID)
		require.NotEqual(t, firstID, secondID)

		output, err := captureStdout(t, first.Clear)
		require.NoError(t, err)
		assert.Equal(t, kittyDeleteCommand(firstID), output)

		output, err = captureStdout(t, second.Clear)
		require.NoError(t, err)
		assert.Equal(t, kittyDeleteCommand(secondID), output)
	})

	t.Run("cleared widget retransmits on next render", func(t *testing.T) {
		widget := NewImageWidget(New(image.NewRGBA(image.Rect(0, 0, 16, 16)))).
			SetProtocol(Kitty).SetSize(2, 1)
		_, err := widget.Render()
		require.NoError(t, err)
		clearedID := widget.imageID

		_, err = captureStdout(t, widget.Clear)
		require.NoError(t, err)
		output, err := captureStdout(t, widget.Clear)
		require.NoError(t, err)
		assert.Empty(t, output, "second clear has nothing left to delete")

		_, err = widget.Render()
		require.NoError(t, err)
		assert.NotZero(t, widget.imageID)
		assert.NotEqual(t, clearedID, widget.imageID)
	})

	t.Run("unrendered widget creates no renderer", func(t *testing.T) {
		img := New(image.NewRGBA(image.Rect(0, 0, 4, 4)))
		widget := NewImageWidget(img)

		output, err := captureStdout(t, widget.Clear)
		require.NoError(t, err)
		assert.Empty(t, output)
		assert.Nil(t, img.renderer)
	})
}

func TestImageWidgetRenderRetiresTheImageItReplaces(t *testing.T) {
	withoutTmux(t)

	shared := New(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	widget := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)
	other := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)

	first, err := widget.Render()
	require.NoError(t, err)
	firstID := widget.imageID
	assert.NotContains(t, first, "a=d", "first render has nothing to retire")

	_, err = other.Render()
	require.NoError(t, err)
	otherID := other.imageID

	widget.Update()
	second, err := widget.Render()
	require.NoError(t, err)
	secondID := widget.imageID
	require.NotEqual(t, firstID, secondID)
	assert.True(t, strings.HasSuffix(second, kittyDeleteCommand(firstID)),
		"replaced image is deleted after the new one is transmitted")
	assert.NotContains(t, second, kittyDeleteCommand(otherID), "another widget's image is preserved")

	cached, err := widget.Render()
	require.NoError(t, err)
	assert.NotContains(t, cached, "a=d", "cached output must not repeat the delete")

	cleared, err := captureStdout(t, widget.Clear)
	require.NoError(t, err)
	assert.Equal(t, kittyDeleteCommand(secondID), cleared)
}

func TestImageWidgetPlaceAtKeepsTheRetireForTheNextRender(t *testing.T) {
	withoutTmux(t)

	widget := NewImageWidget(New(image.NewRGBA(image.Rect(0, 0, 16, 16)))).
		SetProtocol(Kitty).SetVirtual(true).SetSize(2, 1)
	_, err := widget.Render()
	require.NoError(t, err)
	firstID := widget.imageID

	widget.SetSize(3, 1)
	placement, err := widget.PlaceAt(0, 0)
	require.NoError(t, err)
	require.NotEqual(t, firstID, widget.imageID)
	assert.NotContains(t, placement, "a=d", "placement string carries no delete")

	rendered, err := widget.Render()
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(rendered, kittyDeleteCommand(firstID)),
		"the image replaced during PlaceAt is still retired")

	cached, err := widget.Render()
	require.NoError(t, err)
	assert.NotContains(t, cached, "a=d", "the delete is returned once")
}

func TestImageWidgetsSharingAnImageNumberOwnDistinctImages(t *testing.T) {
	withoutTmux(t)

	shared := New(image.NewRGBA(image.Rect(0, 0, 16, 16))).ImageNum(5)
	older := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)
	newer := NewImageWidget(shared).SetProtocol(Kitty).SetSize(2, 1)

	olderOutput, err := older.Render()
	require.NoError(t, err)
	newerOutput, err := newer.Render()
	require.NoError(t, err)

	for _, output := range []string{olderOutput, newerOutput} {
		assert.NotContains(t, output, "I=5", "a widget must not transmit by image number")
	}
	require.NotZero(t, older.imageID)
	require.NotEqual(t, older.imageID, newer.imageID)
	assert.Contains(t, olderOutput, fmt.Sprintf("i=%d,", older.imageID))
	assert.Contains(t, newerOutput, fmt.Sprintf("i=%d,", newer.imageID))

	olderID := older.imageID
	cleared, err := captureStdout(t, older.Clear)
	require.NoError(t, err)
	assert.Equal(t, kittyDeleteCommand(olderID), cleared,
		"clearing the older widget deletes its own image, not the newest with the number")

	assert.Equal(t, 5, shared.imageNum, "the caller's image keeps its configuration")
}

func TestImageWidgetRerendersAfterFeatureCacheInvalidation(t *testing.T) {
	withoutTmux(t)
	t.Cleanup(ClearFeatureCache)

	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	ClearFeatureCache()
	widget := NewImageWidget(New(image.NewRGBA(image.Rect(0, 0, 16, 16)))).SetSize(2, 1)

	fallback, err := widget.Render()
	require.NoError(t, err)
	require.NotContains(t, fallback, "\x1b_G", "halfblocks output carries no Kitty command")
	require.Zero(t, widget.imageID)

	t.Setenv("TERMIMG_BYPASS_DETECTION", "kitty")
	cached, err := widget.Render()
	require.NoError(t, err)
	assert.Equal(t, fallback, cached, "detection is cached until it is invalidated")

	ClearFeatureCache()
	upgraded, err := widget.Render()
	require.NoError(t, err)
	assert.Contains(t, upgraded, "\x1b_Ga=T", "the widget must re-render with the newly detected protocol")
	kittyID := widget.imageID
	require.NotZero(t, kittyID)

	again, err := widget.Render()
	require.NoError(t, err)
	assert.Equal(t, upgraded, again, "an unchanged generation keeps the cached output")

	t.Setenv("TERMIMG_BYPASS_DETECTION", "halfblocks")
	ClearFeatureCache()
	downgraded, err := widget.Render()
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(downgraded, kittyDeleteCommand(kittyID)),
		"falling back retires the Kitty image the widget owned")
	assert.Zero(t, widget.imageID)
}
