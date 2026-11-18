//go:build windows

package win

import "testing"

// heldWindow is a Panel window held hidden while a click runs, as its UI
// thread sees it. Its steps run one at a time, as the UI thread runs them.
type heldWindow struct{ visible, closed bool }

func (h *heldWindow) closeIfHidden() {
	closeIfStillHidden(func() bool { return h.visible }, func() { h.closed = true })
}

// answer is the launcher's show request as the window answers it: a closed
// window answers nothing.
func (h *heldWindow) answer() bool {
	if h.closed {
		return false
	}
	return showOnRequest(func() bool { return h.visible }, func() bool { return false }, func(uintptr) { h.visible = true }) == 1
}

// The last click ends just as the person opens the Panel again. Whichever
// step the UI thread runs first, a Panel window ends up on screen: the held
// window shown again and kept, or a new window of the launch's own.
func TestAHeldWindowAndALaunchNeverLeaveNothingOnScreen(t *testing.T) {
	for _, order := range []string{"show first", "close first"} {
		t.Run(order, func(t *testing.T) {
			window := &heldWindow{}
			var shown bool
			if order == "show first" {
				shown = window.answer()
				window.closeIfHidden()
			} else {
				window.closeIfHidden()
				shown = window.answer()
			}
			found, legacy := settingsShowFound(shown, func() bool { return !window.closed })
			onScreen := found && window.visible && !window.closed || found && legacy && !window.closed
			ownWindow := !found
			if !onScreen && !ownWindow {
				t.Fatalf("nothing on screen: found=%t legacy=%t window=%+v", found, legacy, *window)
			}
			if order == "show first" && (!found || legacy || window.closed) {
				t.Fatalf("the held window shown again must stay open: found=%t legacy=%t window=%+v", found, legacy, *window)
			}
			if order == "close first" && found {
				t.Fatal("a closed window counted as found; the launch must open its own")
			}
		})
	}
}
