package main

import (
	"path/filepath"
	"testing"
)

// The awake row of a download the command line started names the command
// line; the Panel's own program keeps its title.
func TestWakeRowNamesTheCommandLine(t *testing.T) {
	dir := t.TempDir()
	runtimeProgram := filepath.Join(dir, "openabstractions.exe")
	panel := filepath.Join(dir, oaPanelFileName+".exe")
	titles := &programTitler{own: []oaProgramTitle{{runtimeProgram, oaProductTitle}, {panel, oaPanelTitle}}, known: map[string]string{}}
	if got := wakeHolderTitle(titles, runtimeProgram); got != "OpenAbstractions command line" {
		t.Errorf("runtime program row: %q", got)
	}
	if got := wakeHolderTitle(titles, panel); got != oaPanelTitle {
		t.Errorf("Panel row: %q", got)
	}
}
