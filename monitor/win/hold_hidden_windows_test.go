//go:build windows

package win

import "testing"

// The person closes the window while a click runs: the window stays, hidden,
// and closes once the click ends. A close with no click running closes it.
func TestAWindowClosedWhileHeldHidesUntilTheHoldEnds(t *testing.T) {
	ready := make(chan *Window, 1)
	done := make(chan error, 1)
	held := make(chan struct{})
	go func() {
		done <- RunHidden("held close probe", func(w *Window) {
			w.closing = func() bool { return holdHidden(w, held) }
			ready <- w
		})
	}()
	w := <-ready
	closed := make(chan struct{})
	w.Do(func() {
		dispatch(uintptr(w.h), wmClose, 0, 0)
		close(closed)
	})
	<-closed
	alive := make(chan bool, 1)
	w.Do(func() {
		visible, _, _ := isWindowVisible.Call(uintptr(w.h))
		alive <- visible == 0
	})
	select {
	case <-done:
		t.Fatal("the window closed while a click was running")
	case hidden := <-alive:
		if !hidden {
			t.Fatal("the held window is visible")
		}
	}
	close(held)
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("the hidden window stayed after the click ended")
	}

	// Nothing held: the close goes on.
	ready2 := make(chan *Window, 1)
	done2 := make(chan error, 1)
	go func() {
		done2 <- RunHidden("free close probe", func(w *Window) {
			w.closing = func() bool { return holdHidden(w, nil) }
			ready2 <- w
		})
	}()
	w2 := <-ready2
	w2.Do(func() {
		if r, _, _ := sendMessage.Call(uintptr(w2.h), wmClose, 0, 0); r != 0 {
			t.Error("WM_CLOSE answered nonzero")
		}
	})
	select {
	case <-done2:
	case <-t.Context().Done():
		t.Fatal("a close with nothing held kept the window")
	}
}
