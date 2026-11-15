package termimg

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTmuxLacksPassthroughOption(t *testing.T) {
	assert.True(t, tmuxLacksPassthroughOption("invalid option: allow-passthrough\n"))
	assert.True(t, tmuxLacksPassthroughOption("unknown option: allow-passthrough"))
	assert.False(t, tmuxLacksPassthroughOption("no server running on /tmp/tmux-501/default"))
	assert.False(t, tmuxLacksPassthroughOption(""))
}
