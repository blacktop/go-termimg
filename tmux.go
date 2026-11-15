package termimg

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
)

var tmuxPassthroughEnabled atomic.Bool

// Global variable to force tmux mode
var (
	forceTmux      bool
	forceTmuxMutex sync.RWMutex
)

// ForceTmux sets the global flag to force tmux passthrough wrapping of
// escape sequences. It does not change any tmux option; see
// EnableTmuxPassthrough.
func ForceTmux(force bool) {
	forceTmuxMutex.Lock()
	defer forceTmuxMutex.Unlock()
	forceTmux = force
}

// IsTmuxForced returns whether tmux mode is being forced
func IsTmuxForced() bool {
	forceTmuxMutex.RLock()
	defer forceTmuxMutex.RUnlock()
	return forceTmux
}

// inTmux checks if running inside tmux or if tmux mode is forced
func inTmux() bool {
	// Check if tmux mode is forced
	if IsTmuxForced() {
		return true
	}

	// Check actual tmux environment
	return os.Getenv("TMUX") != "" || os.Getenv("TERM_PROGRAM") == "tmux"
}

// EnableTmuxPassthrough turns on tmux's allow-passthrough option for the
// current pane by running `tmux set -p allow-passthrough on`. Graphics
// protocols need that option to reach the outer terminal. tmux leaves it off
// by default, so this package never changes it implicitly: call this from an
// application that wants images to work in tmux without user configuration.
// Terminal queries need passthrough as well, so a successful call discards
// cached detection results and the next query runs again.
func EnableTmuxPassthrough() error {
	output, err := exec.Command("tmux", "set", "-p", "allow-passthrough", "on").CombinedOutput()
	if err != nil && !tmuxLacksPassthroughOption(string(output)) {
		return fmt.Errorf("failed to enable tmux allow-passthrough for the current pane: %w: %s",
			err, strings.TrimSpace(string(output)))
	}
	tmuxPassthroughEnabled.Store(true)
	ClearFeatureCache()
	return nil
}

// tmuxLacksPassthroughOption reports whether tmux rejected allow-passthrough
// as an option it does not have. tmux before 3.3 has no such option and
// always passes sequences through, so there is nothing to enable.
func tmuxLacksPassthroughOption(output string) bool {
	return strings.Contains(output, "option: allow-passthrough")
}

// IsTmuxPassthroughEnabled returns whether EnableTmuxPassthrough has succeeded
func IsTmuxPassthroughEnabled() bool {
	return tmuxPassthroughEnabled.Load()
}

// wrapTmuxPassthrough wraps an escape sequence for tmux passthrough if needed
// This ensures graphics protocols can pass through tmux to the outer terminal
func wrapTmuxPassthrough(output string) string {
	// tmux passthrough format: \ePtmux;\e{escaped_sequence}\e\\
	// All \e (ESC) characters in the sequence must be doubled
	return "\x1bPtmux;\x1b" + strings.ReplaceAll(output, "\x1b", "\x1b\x1b") + "\x1b\\"
}

// getTmuxEscapeSequences returns the appropriate escape sequences for tmux mode
func getTmuxEscapeSequences() (start, escape, end string) {
	if inTmux() {
		return "\x1bPtmux;", "\x1b\x1b", "\x1b\\"
	}
	return "", "\x1b", ""
}

// inScreen checks if running inside GNU Screen
func inScreen() bool {
	return strings.HasPrefix(os.Getenv("TERM"), "screen")
}
