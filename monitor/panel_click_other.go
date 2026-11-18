//go:build !windows

package main

// holdPanelProcess returns once done closes or the Panel's lifetime ends.
func holdPanelProcess(done <-chan struct{}) {
	select {
	case <-done:
	case <-panelLifetime.Done():
	}
}

// endPanelOnSessionEnd: the platform's own end of the process ends the
// Panel's clicks.
func endPanelOnSessionEnd() {}
