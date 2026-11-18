package main

import (
	"log/slog"
	"strings"
	"testing"
)

// A check that outlasts its budget writes one line naming the step it
// stands in.
func TestALateCheckNamesItsStep(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.settings = stand.helper
	shortStartCheck(t)
	stuck := &stuckFirstRead{standInIntegration: stand, entered: make(chan struct{}), release: make(chan struct{})}
	host.integrationCalls = stuck
	var out lockedBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	t.Cleanup(func() {
		close(stuck.release)
		for {
			records, changed := run.d.connections.read()
			if r := records["oa-codex-integration"]; r.CheckReason != "" {
				return
			}
			<-changed
		}
	})
	host.checkWithin(t.Context(), "oa-codex-integration")
	if line := out.String(); !strings.Contains(line, "did not end within its budget") || !strings.Contains(line, `step="start the helper and read the app's settings"`) {
		t.Fatalf("the late check's line names no step: %q", line)
	}
}
