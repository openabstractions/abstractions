package main

import (
	"context"
	"strings"
	"testing"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The runtime's saved-permission records become one Activity row each,
// naming no program, and refresh the timeline.
func TestRightsStateRecordsProjectActivityRows(t *testing.T) {
	mismatch := logwire.Record{Time: "2026-12-05T09:00:00Z", Msg: "Permissions changed unexpectedly",
		Attrs: map[string]string{"oa_event": rightsIntegrityActivityEvent, "mismatch": "0123456789abcdef"}}
	missing := logwire.Record{Time: "2026-12-05T09:01:00Z", Msg: "Saved permissions are unavailable",
		Attrs: map[string]string{"oa_event": rightsUnavailableActivityEvent}}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage,
		AtEnd: true, Records: []logwire.Record{mismatch, missing}}}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, (&servicePanel{}).handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if len(page.Events) != 2 || page.Events[0].What != "Permissions changed unexpectedly" ||
		page.Events[1].What != "Saved permissions are unavailable" || page.Events[0].Program != "" ||
		strings.Contains(response.Body.String(), "0123456789abcdef") {
		t.Fatalf("expected two saved-permission rows: %s", response.Body.String())
	}
	for _, record := range []logwire.Record{mismatch, missing} {
		if sections := runtimeRecordSections(record); len(sections) != 1 || sections[0] != "elevated" {
			t.Fatalf("the record must refresh the timeline: %v", sections)
		}
	}
}
