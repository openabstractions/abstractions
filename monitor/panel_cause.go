package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// panelCauseHeader carries a failed Panel call's cause as one word. The
// page's call() puts it on the thrown error as error.cause, and the page
// words the failure from it; the response body stays the technical text.
const panelCauseHeader = "X-Panel-Cause"

// Cause words of a failed connection change.
const (
	causeRestartRequired = "restart_required"
	causeInProgress      = "in_progress"
	causeChanged         = "changed"
	causeStopped         = "stopped"
	causeDeadline         = "deadline"
)

// panelErrorCause is err's cause word, read from the error chain's types; ""
// when no word fits.
func panelErrorCause(err error) string {
	if cause := serviceFailureCause(err); cause != "" {
		return cause
	}
	var pending *agentConnectionUpdatePending
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return causeDeadline
	case errors.As(err, &pending), errors.Is(err, setup.ErrAgentUpdateRestartRequired):
		return causeRestartRequired
	case errors.Is(err, setup.ErrAgentChangeInProgress):
		return causeInProgress
	case errors.Is(err, setup.ErrAgentStopChanged):
		return causeChanged
	case errors.Is(err, setup.ErrAgentStopCheck), errors.Is(err, setup.ErrAgentStopSave):
		return causeStopped
	}
	return ""
}

// panelFail writes err as a failed Panel call with status code and its cause
// word.
func panelFail(w http.ResponseWriter, err error, code int) {
	if cause := panelErrorCause(err); cause != "" {
		w.Header().Set(panelCauseHeader, cause)
	}
	http.Error(w, err.Error(), code)
}
