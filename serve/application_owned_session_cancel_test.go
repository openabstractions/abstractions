package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A caller that stops waiting tells the application with
// notifications/cancelled naming its request and gives the session back at
// once. An application that stays silent after the cancel, as the newest protocol
// asks, keeps its session; one that answers late keeps it too, and its late
// answer never reaches the next caller.
func TestOwnedApplicationSessionCancelsAnAbandonedCommand(t *testing.T) {
	for _, late := range []bool{false, true} {
		s, server := ownedSessionFixture(t, nil)
		r := ownedFixtureInitialize(t, s, server, "2025-11-25")
		base, stopBase := testWaitContext(t, t.Context())
		frames := make(chan map[string]json.RawMessage, 4)
		go func() {
			defer close(frames)
			for {
				line, err := listen.ReadFrameFrom(r, ownedApplicationFrameLimit)
				if err != nil {
					return
				}
				var frame map[string]json.RawMessage
				if json.Unmarshal(line, &frame) != nil {
					return
				}
				frames <- frame
			}
		}()
		next := func() map[string]json.RawMessage {
			t.Helper()
			select {
			case f, ok := <-frames:
				if !ok {
					t.Fatal("the session stopped writing")
				}
				return f
			case <-base.Done():
				t.Fatal("no frame came")
			}
			return nil
		}
		answer := func(id json.RawMessage, job string) {
			result, err := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeAccepted, Job: job, Effects: "{}"})
			if err != nil {
				t.Fatal(err)
			}
			ownedFixtureReply(server, id, map[string]any{"structuredContent": json.RawMessage(result)})
		}
		call := func(ctx context.Context) <-chan string {
			done := make(chan string, 1)
			go func() {
				out, err := s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
				if err != nil {
					done <- "error: " + err.Error()
					return
				}
				done <- string(out)
			}()
			return done
		}
		first, leave := context.WithCancel(base)
		done := call(first)
		sent := next()
		for range 2 {
			_ = listen.WriteFrameTo(server, []byte(`{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{}}`), ownedApplicationFrameLimit)
		}
		leave()
		if got := <-done; !strings.Contains(got, errOwnedApplicationAbandoned.Error()) {
			t.Fatal("the caller was not abandoned:", got)
		}
		cancel := next()
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if string(cancel["method"]) != `"notifications/cancelled"` || json.Unmarshal(cancel["params"], &params) != nil || string(params.RequestID) != string(sent["id"]) {
			t.Fatalf("the abandoned command %s got no cancel: %v", sent["id"], cancel)
		}
		done = call(base)
		second := next()
		if late {
			answer(sent["id"], "late-work")
		}
		answer(second["id"], "next-work")
		if got := <-done; !strings.Contains(got, "next-work") {
			t.Fatalf("late %t: the next caller got %s", late, got)
		}
		select {
		case <-s.done:
			t.Fatalf("late %t: the session retired", late)
		default:
		}
		stopBase()
		s.Close()
	}
	_ = errors.New
}
