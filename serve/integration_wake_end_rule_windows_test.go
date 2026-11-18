//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// turnEndingHelper is the example helper with a wake_end that answers
// applied at once and records each call's WakeRequest.
type turnEndingHelper struct {
	*exampleIntegrationHelper
	mu   sync.Mutex
	ends [][]byte
}

func (e *turnEndingHelper) wakeEnd(_ context.Context, _, _, name string, payload []byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ends = append(e.ends, append([]byte(nil), payload...))
	return name == exampleIntegrationApp
}

func (e *turnEndingHelper) endCalls() [][]byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([][]byte(nil), e.ends...)
}

// wakeEndFlow is a closed chat woken once through the example integration,
// whose helper can answer wake_end, with the manifest the registry keeps.
func wakeEndFlow(t *testing.T, app, panel []byte) (*turnEndingHelper, *exampleWakeFlow) {
	t.Helper()
	f, key, _ := newNoTurnWakeFlowOf(t, "", newExampleWakeFlowOf(t, "", app, panel))
	helper := &turnEndingHelper{exampleIntegrationHelper: f.helper}
	f.h.integrations = helper
	r := f.wakeOnce(t, key)
	f.h.messageStarts.wait()
	if len(f.helper.calls()) == 0 || r.Start == nil {
		t.Fatalf("the chat was not woken: %+v", r.Start)
	}
	return helper, f
}

// offeringWakeEnd is the example integration's manifest with a wake_end
// verb.
func offeringWakeEnd(app []byte) []byte {
	return bytes.Replace(app, []byte(`"verbs": [`), []byte(`"verbs": [
    {
      "name": "wake_end",
      "class": "send",
      "input_schema": {"type":"object","properties":{"context":{"type":"string"},"pointer":{"type":"string"},"chat":{"type":"object"}},"required":["context","pointer"],"additionalProperties":false}
    },`), 1)
}

// heldTurnEndHelper is the example helper whose wake_end waits until the
// test releases it; entered closes when the first wake_end is asked.
type heldTurnEndHelper struct {
	*exampleIntegrationHelper
	entered chan struct{}
	once    sync.Once
	release chan struct{}
}

func (e *heldTurnEndHelper) wakeEnd(ctx context.Context, _, _, _ string, _ []byte) bool {
	e.once.Do(func() { close(e.entered) })
	select {
	case <-e.release:
		return true
	case <-ctx.Done():
		return false
	}
}

// The chat's hold lasts until the woken turn's end has been handled: a
// second message of the chat that arrives while the runtime waits for that
// end starts no second turn.
func TestSecondMessageDuringATurnsEndStartsNoTurn(t *testing.T) {
	app, panel := exampleIntegrationDocuments(t)
	f, key, _ := newNoTurnWakeFlowOf(t, "", newExampleWakeFlowOf(t, "", offeringWakeEnd(app), panel))
	helper := &heldTurnEndHelper{exampleIntegrationHelper: f.helper, entered: make(chan struct{}), release: make(chan struct{})}
	f.h.integrations = helper
	released := false
	defer func() {
		if !released {
			close(helper.release)
		}
	}()
	first, err := f.store.readRecord(f.run.ctx, key)
	if err != nil || first == nil {
		t.Fatal(first, err)
	}
	if err := f.h.progressMessageStart(f.run.ctx, key, first); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	select {
	case <-helper.entered:
	case <-t.Context().Done():
		t.Fatal("wake_end was never asked")
	}
	second, r, _ := f.send(1)
	err = f.h.progressMessageStart(f.run.ctx, second, r)
	if err != nil && !errors.Is(err, errMessageChatHeld) && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	fresh, err := f.store.readRecord(f.run.ctx, second)
	if err != nil || fresh == nil {
		t.Fatal(fresh, err)
	}
	if fresh.Start != nil || len(f.helper.calls()) != 1 {
		t.Fatalf("a second start was claimed while the first turn's end was handled: %+v", fresh.Start)
	}
	released = true
	close(helper.release)
	f.h.messageStarts.wait()
}

// A plug whose kept manifest offers no wake_end is never asked for its
// turn's end: its page keeps the next-Wait rule, and the start leaves no
// woken-turn link behind. The same helper under a manifest that offers
// wake_end is asked once, with the WakeRequest its wake took.
func TestPlugWithoutWakeEndKeepsTheNextWaitRule(t *testing.T) {
	app, panel := exampleIntegrationDocuments(t)
	helper, f := wakeEndFlow(t, app, panel)
	if got := helper.endCalls(); len(got) != 0 {
		t.Fatalf("a plug without wake_end was asked %d times", len(got))
	}
	f.h.wokenTurnOwners.Range(func(key, _ any) bool {
		t.Fatalf("a woken-turn link outlived the start: %v", key)
		return false
	})

	helper, f = wakeEndFlow(t, offeringWakeEnd(app), panel)
	ends := helper.endCalls()
	wakes := f.helper.calls()
	if len(ends) != 1 || len(wakes) != 1 {
		t.Fatalf("%d wake_end calls after %d wakes, want one each", len(ends), len(wakes))
	}
	if got, err := msg.DecodeWakeRequest(ends[0]); err != nil || got.Pointer != wakes[0].Pointer || got.Context != wakes[0].Context {
		t.Fatalf("wake_end took %+v %v, want the wake's request %+v", got, err, wakes[0])
	}
}
