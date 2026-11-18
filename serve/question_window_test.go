package main

import (
	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
)

// permittedAtOnce answers every permission request as permitted.
type permittedAtOnce struct{ askswire.PermissionApplication }

func (permittedAtOnce) Request(askswire.PermissionIntent) (askswire.PermissionObservation, error) {
	return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted}, nil
}

func (permittedAtOnce) Observe(string, int64) (askswire.PermissionObservation, error) {
	return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted}, nil
}

// A command that waits for the person says at once when no question window
// is open that the answer is given in the Panel, and still waits for it.
func TestAWaitingCommandSaysTheAnswerIsInThePanel(t *testing.T) {
	saved := questionWindowWatching
	t.Cleanup(func() { questionWindowWatching = saved })
	for _, watching := range []bool{false, true} {
		questionWindowWatching = func() bool { return watching }
		reads := 0
		read := func() error {
			reads++
			if reads == 1 {
				return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: errLogsNotPermitted}
			}
			return nil
		}
		permission := func(context.Context) (*askswire.PermissionApplicationClient, error) {
			return askswire.NewPermissionApplicationClient(&askswire.PermissionApplicationDispatcher{Handler: permittedAtOnce{}}), nil
		}
		var diagnostics bytes.Buffer
		if err := logsWithConsent(t.Context(), read, permission, "runtime", &diagnostics); err != nil || reads != 2 {
			t.Fatalf("watching %v: %v after %d reads", watching, err, reads)
		}
		if said := strings.Contains(diagnostics.String(), noQuestionWindowWords); said == watching {
			t.Fatalf("watching %v: the command said %q", watching, diagnostics.String())
		}
	}
}
