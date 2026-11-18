package main

import (
	"context"
	"strings"
	"testing"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

func TestWaitingNoticePostFailureProjectsOneSafeActivityRow(t *testing.T) {
	record := logwire.Record{Time: "2026-11-30T09:00:00Z", Msg: "SECRET_RAW_TEXT",
		Attrs: map[string]string{"oa_event": waitingNoticeFailureActivityEvent, "outcome": "unavailable", "event_id": "opaque"}}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage,
		AtEnd: true, Records: []logwire.Record{record, record, {Time: record.Time, Msg: "normal notification"}}}}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, (&servicePanel{}).handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if len(page.Events) != 1 || page.Events[0].What != "Waiting notification" || page.Events[0].Result != "Could not post" ||
		strings.Contains(response.Body.String(), "SECRET_") {
		t.Fatalf("expected one safe Activity row: %s", response.Body.String())
	}
	if sections := runtimeRecordSections(record); len(sections) != 1 || sections[0] != "elevated" {
		t.Fatalf("the record must refresh the timeline: %v", sections)
	}
}
