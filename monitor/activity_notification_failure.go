package main

import (
	"time"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

const waitingNoticeFailureActivityEvent = "notification.waiting.post_failed"

// The trusted runtime log carries only the phase and fixed service outcome.
// The Activity row needs neither the receiver identity nor any notice text.
func waitingNoticeFailureActivityLine(record logwire.Record) (activityEvent, bool) {
	if record.Attrs["oa_event"] != waitingNoticeFailureActivityEvent {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	return activityEvent{At: at.UnixMilli(), App: "OpenAbstractions", What: "Waiting notification", Result: "Could not post"}, true
}
