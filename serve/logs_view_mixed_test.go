package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// mixedLogsView answers one page: rows from the sources the caller may read
// and the native sources it may not.
type mixedLogsView struct{ page wire.ViewPage }

func (m mixedLogsView) Read(wire.ViewSelection, string, int64) (wire.ViewPage, error) {
	return m.page, nil
}

func (m mixedLogsView) Observe(wire.ViewSelection, string, int64, int64) (wire.ViewPage, error) {
	return m.page, nil
}

// A plain logs read with readable and refused sources prints every readable
// row and one line naming the refused sources and why.
func TestLogsPrintsReadableSourcesAndNamesTheRefused(t *testing.T) {
	selection, err := logsViewSelection("", []string{"oa", "windows/application", "windows/system", "linux/user-journal"}, "info", "", "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rows := []wire.ViewRow{
		{Source: "oa", Tier: wire.ViewTierDisk, Record: wire.Record{Time: "2026-12-17T08:00:02Z", Level: 0, Msg: "runtime ready"}},
		{Source: "linux/user-journal", Tier: wire.ViewTierNative, Record: wire.Record{Time: "2026-12-17T08:00:01Z", Level: 0, Msg: "session started"}},
	}
	view := mixedLogsView{wire.ViewPage{Outcome: wire.ViewOutcomePage, Rows: rows, AtEnd: true, Gaps: []string{}, Refused: []string{"windows/application", "windows/system"}}}
	var output, diagnostics bytes.Buffer
	if err := readLogsView(context.Background(), view, logsViewRequest{selection: selection}, &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"runtime ready", "session started"} {
		if !strings.Contains(output.String(), msg) {
			t.Errorf("readable row %q missing:\n%s", msg, output.String())
		}
	}
	lines := strings.Split(strings.TrimSpace(diagnostics.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "windows/application, windows/system") || !strings.Contains(lines[0], "the person's answer in the Panel") {
		t.Errorf("refusal line: %q", diagnostics.String())
	}

	view.page.Rows = []wire.ViewRow{}
	output.Reset()
	diagnostics.Reset()
	if err := readLogsView(context.Background(), view, logsViewRequest{selection: selection}, &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 || !strings.Contains(diagnostics.String(), "have no rows in this window") {
		t.Errorf("an empty readable window: %q %q", output.String(), diagnostics.String())
	}
}
