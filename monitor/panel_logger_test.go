package main

import (
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The window's failure reaches the Logs page of a real isolated runtime as
// the Panel's record, with its level, message, component and cause, and the
// account's home folder left out.
func TestPanelWindowFailureReachesTheLogsPage(t *testing.T) {
	own(t)
	panelLoggingRuntime(t, nil)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	route := startPanelLogging("window")
	slog.Warn("panel window: could not open", "page", "/overview", "cause", errors.New("open "+filepath.Join(home, "panel.json")+": denied"))
	log.Printf("a line through the standard logger")
	route.Stop()

	h := newTestPanel(t).handler("test-key")
	r := panelRequest(t, h, "/logging?cursor=", nil)
	page := decodePanel[logView](t, r.Code, r.Body.Bytes())
	byMessage := map[string]logRecordView{}
	for _, record := range page.Records {
		byMessage[record.Message] = record
	}
	failure, ok := byMessage["panel window: could not open"]
	if !ok {
		t.Fatalf("the window's failure is not on the Logs page: %+v", page.Records)
	}
	if failure.Program != panelProgram || failure.Level != int64(slog.LevelWarn) || failure.Attrs["component"] != "window" || failure.Attrs["page"] != "/overview" {
		t.Fatalf("window failure record %+v", failure)
	}
	if cause := failure.Attrs["cause"]; strings.Contains(cause, home) || !strings.Contains(cause, "~") {
		t.Fatalf("the cause keeps the home folder: %q", cause)
	}
	line, ok := byMessage["a line through the standard logger"]
	if !ok || line.Level != int64(slog.LevelInfo) || line.Attrs["component"] != "window" {
		t.Fatalf("standard logger line %+v", line)
	}
}
