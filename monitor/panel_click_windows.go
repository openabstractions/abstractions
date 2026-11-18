//go:build windows

package main

import "github.com/openabstractions/abstractions/monitor/win"

// endPanelOnSessionEnd makes a committed session end, or Restart Manager
// closing the Panel for an update, end the Panel process and every click
// still running.
func endPanelOnSessionEnd() { win.OnEndSession(endPanelLifetime) }

// holdPanelProcess keeps a hidden window while clicks run after the Panel
// window closed, so a session end or Restart Manager can close this process
// as it closes the window. It returns once done closes or the Panel's
// lifetime ends.
func holdPanelProcess(done <-chan struct{}) {
	err := win.RunHidden(panelWindowTitle, func(w *win.Window) {
		go func() {
			select {
			case <-done:
			case <-panelLifetime.Done():
			}
			w.Do(w.Close)
		}()
	})
	if err != nil {
		select {
		case <-done:
		case <-panelLifetime.Done():
		}
	}
}
