//go:build windows && !panel

package win

import (
	"testing"
	"time"
)

// A question window made while the session's last input was the keyboard
// opens with its focus mark hidden; Tab inside the window shows it. The
// window is drawn on a private desktop nobody switches to.
func TestPermissionFocusMarkHiddenUntilKeyboard(t *testing.T) {
	if !modernPermissionFor(QuestionPrompt{Permission: true}, windowsVersion()) {
		t.Skip("needs the Windows 11 renderer")
	}
	deadline, ok := t.Deadline()
	inTime := func() bool { return !ok || time.Now().Before(deadline) }
	countPermissionChimes(t)
	desktop := newRenderDesktop(t)
	prompt := QuestionPrompt{Title: "OpenAbstractions", Permission: true, Level: PromptLevelYellow, Default: "not_now", Dismiss: "not_now",
		Choices: []QuestionChoice{{"Allow", "allow"}, {"Not now", "not_now"}}, Details: "Program: example.exe",
		PermissionView: &PermissionView{Question: "Allow Example to use the local AI models?", Requester: "Example"}}
	// open shows the question, waits until its own cue state is in force,
	// reports whether its first button hides the focus mark, presses Tab and
	// reports it again, then closes the window.
	open := func() (atOpen, afterTab bool) {
		activePermissionDialog.Store(0)
		shown := make(chan error, 1)
		onRenderDesktop(t, desktop, func() {
			defer withPanelManifest(t)()
			_, err := ShowQuestion(Occurrence{ID: "fixture-focus-cues", Prompt: prompt})
			shown <- err
		})
		var hwnd uintptr
		for hwnd == 0 && inTime() {
			hwnd = activePermissionDialog.Load()
			time.Sleep(time.Millisecond)
		}
		if hwnd == 0 {
			t.Fatal("the question did not appear")
		}
		owned := func() (button uintptr) {
			permissionDialogs.Lock()
			defer permissionDialogs.Unlock()
			if d := permissionDialogs.windows[hwnd]; d != nil && d.cuesOwned.Load() && len(d.buttons) > 0 {
				button = d.buttons[0]
			}
			return button
		}
		<-onRenderDesktop(t, desktop, func() {
			var button uintptr
			for button == 0 && inTime() {
				button = owned()
				time.Sleep(time.Millisecond)
			}
			hidden := func() bool {
				state, _, _ := sendMessage.Call(button, permissionWMQueryUIState, 0, 0)
				return state&permissionUISFHideFocus != 0
			}
			atOpen = hidden()
			postMessage.Call(button, 0x0100, 0x09, 0) // WM_KEYDOWN, VK_TAB
			postMessage.Call(button, 0x0101, 0x09, 0) // WM_KEYUP
			for hidden() && inTime() {
				time.Sleep(time.Millisecond)
			}
			afterTab = !hidden()
		})
		sendMessage.Call(hwnd, permissionWMClose, 0, 0)
		if err := <-shown; err != nil {
			t.Fatal(err)
		}
		return atOpen, afterTab
	}
	// The first window leaves the keyboard as the desktop's last input; the
	// dialog manager would open the next one with every focus mark shown.
	for i := range 2 {
		atOpen, afterTab := open()
		if !atOpen {
			t.Fatalf("window %d opens with the focus mark shown", i+1)
		}
		if !afterTab {
			t.Fatalf("Tab in window %d did not show the focus mark", i+1)
		}
	}
}
