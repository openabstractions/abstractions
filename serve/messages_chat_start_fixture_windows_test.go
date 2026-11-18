//go:build windows

package main

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// chatStartFixture is a question to a closed chat of the integration
// "receiver", registered through the applications@3 registry with the
// example integration's documents, enrolled, and woken through its wake verb.
// The chat was launched in a folder named work.
// The person allowed all of the integration's tools for turns the sender
// starts, so its wake is on; the sender's start permit is not yet given.
// calls counts the wakes that reached the integration's helper.
func chatStartFixture(t *testing.T) (*applicationsHost, string, *messageRecord, *atomic.Int32) {
	t.Helper()
	app, panel := exampleIntegrationDocumentsNamed(t, "receiver")
	f := newExampleWakeFlowNamed(t, filepath.Join(t.TempDir(), "work"), "receiver", app, panel)
	if err := f.policy.policy.Set(rights.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true); err != nil {
		t.Fatal(err)
	}
	// The start settings are the standard ones.
	f.h.messageStartSettings = nil
	calls := &atomic.Int32{}
	waker := &chatStartWaker{helper: f.helper, directory: f.run.d}
	f.h.integrations = waker
	f.run.d.launchMessageStart = func(context.Context, applicationMessageStartRequest, func(context.Context) error) error {
		calls.Add(1)
		return nil
	}
	key, r, _ := f.send(0)
	return f.h, key, r, calls
}

// chatStartWaker is the integration's helper instance as the fixture's tests
// drive it: each wake first runs the directory's launchMessageStart, which
// the tests set to count, hold or fail the turn, and a wake whose turn did
// not fail is answered by the example helper.
type chatStartWaker struct {
	helper    *exampleIntegrationHelper
	directory *applicationDirectory
}

func (w *chatStartWaker) wake(ctx context.Context, account, desktop, name string, payload []byte, authority func(context.Context) error) applicationMessageStartResult {
	if launch := w.directory.launchMessageStart; launch != nil {
		if err := launch(ctx, applicationMessageStartRequest{Application: name, Session: desktop, Account: account}, authority); err != nil {
			return applicationMessageStartResult{State: "unknown", Reason: "wake"}
		}
	}
	return w.helper.wake(ctx, account, desktop, name, payload, authority)
}
