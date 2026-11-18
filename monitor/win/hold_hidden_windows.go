//go:build windows

package win

// holdHidden hides win instead of closing it while held is open, and closes
// it once held closes and the window is still hidden. A nil held lets the
// close go on. It runs on the UI thread.
func holdHidden(win *Window, held <-chan struct{}) bool {
	if held == nil {
		return false
	}
	showWindow.Call(uintptr(win.h), 0) // SW_HIDE
	go func() {
		<-held
		win.Do(func() { closeIfStillHidden(win.visible, win.Close) })
	}()
	return true
}

// closeIfStillHidden closes a held window that nobody showed again. It runs
// on the UI thread, as does the launcher's show request, so the two never
// overlap: a request answered first leaves the window visible and open, and
// a window closed first answers no request.
func closeIfStillHidden(visible func() bool, close func()) {
	if !visible() {
		close()
	}
}

// showOnRequest answers a later launch's show request on the UI thread: a
// minimized window is restored, a hidden one shown. It reports the window
// on screen.
func showOnRequest(visible, minimized func() bool, show func(command uintptr)) uintptr {
	switch {
	case minimized():
		show(9) // SW_RESTORE
	case !visible():
		show(5) // SW_SHOW
	}
	return 1
}

func (w *Window) visible() bool {
	visible, _, _ := isWindowVisible.Call(uintptr(w.h))
	return visible != 0
}

func (w *Window) minimized() bool {
	minimized, _, _ := isIconic.Call(uintptr(w.h))
	return minimized != 0
}

func (w *Window) show(command uintptr) { showWindow.Call(uintptr(w.h), command) }
