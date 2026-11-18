package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An abandoned command's drain has no fixed span. The late answer ends the
// drain and the next command is sent; closing the session ends a drain whose
// answer never comes. A queued caller whose wait ends first retires the
// session (TestApplicationV3HungCommandRetiresTheSession).
func TestOwnedApplicationSessionDrainEndsWithAnswerOrSession(t *testing.T) {
	s, server := ownedSessionFixture(t, nil)
	r := ownedFixtureInitialize(t, s, server, "2025-11-25")
	base, stopBase := testWaitContext(t, t.Context())
	defer stopBase()
	sent := make(chan json.RawMessage, 4)
	go func() {
		for {
			request := ownedFixtureRequest(t, r)
			if request == nil {
				return
			}
			sent <- request["id"]
		}
	}()
	result, err := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeAccepted, Job: "late-work", Effects: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(id json.RawMessage) {
		ownedFixtureReply(server, id, map[string]any{"structuredContent": json.RawMessage(result)})
	}
	// reading proves the call reached its read loop, past its write: the
	// reader hands this notification to the loop, and a second frame is read
	// only once the loop took the first.
	reading := func() {
		for range 2 {
			_ = listen.WriteFrameTo(server, []byte(`{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{}}`), ownedApplicationFrameLimit)
		}
	}
	call := func(ctx context.Context) <-chan error {
		done := make(chan error, 1)
		go func() {
			out, err := s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
			if err == nil && !strings.Contains(string(out), "late-work") {
				err = errors.New("unexpected result " + string(out))
			}
			done <- err
		}()
		return done
	}

	// The first caller leaves after its command was sent.
	first, leave := context.WithCancel(base)
	done := call(first)
	var abandoned json.RawMessage
	select {
	case abandoned = <-sent:
	case err := <-done:
		t.Fatal("the first command was not sent", err)
	}
	reading()
	leave()
	if err := <-done; !errors.Is(err, errOwnedApplicationAbandoned) {
		t.Fatal("the first caller was not abandoned", err)
	}

	// The late answer ends the drain; the next command is sent and answered.
	// The reader still hands the second acknowledgement to the next caller;
	// the late answer is written beside that.
	go answer(abandoned)
	done = call(base)
	select {
	case id := <-sent:
		answer(id)
	case err := <-done:
		t.Fatal("the command after the drain was not sent", err)
	}
	if err := <-done; err != nil {
		t.Fatal("the command after the drain", err)
	}

	// A drain whose answer never comes ends with the session.
	next, leaveNext := context.WithCancel(base)
	done = call(next)
	select {
	case <-sent:
	case err := <-done:
		t.Fatal("the fourth command was not sent", err)
	}
	reading()
	leaveNext()
	if err := <-done; !errors.Is(err, errOwnedApplicationAbandoned) {
		t.Fatal("the second caller was not abandoned", err)
	}
	s.Close()
}

// A caller that stops waiting after its request's write returned, before
// the write's result is reported, abandons a whole request: the session
// drains its answer and stays open for the next command.
func TestOwnedApplicationSessionCancelAfterWriteKeepsSession(t *testing.T) {
	s, server := ownedSessionFixture(t, nil)
	r := ownedFixtureInitialize(t, s, server, "2025-11-25")
	base, stopBase := testWaitContext(t, t.Context())
	defer stopBase()
	sent := make(chan json.RawMessage, 2)
	go func() {
		for {
			request := ownedFixtureRequest(t, r)
			if request == nil {
				return
			}
			sent <- request["id"]
		}
	}()
	result, err := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeAccepted, Job: "late-work", Effects: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(id json.RawMessage) {
		ownedFixtureReply(server, id, map[string]any{"structuredContent": json.RawMessage(result)})
	}
	returned, release := make(chan struct{}), make(chan struct{})
	first := true
	s.written = func() {
		if first {
			first = false
			close(returned)
			<-release
		}
	}
	ctx, cancel := context.WithCancel(base)
	done := make(chan error, 1)
	go func() {
		_, err := s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		done <- err
	}()
	<-returned // the write returned; its result is not reported yet
	cancel()
	if err := <-done; !errors.Is(err, errOwnedApplicationAbandoned) {
		t.Fatal("a cancel after the write did not abandon the request", err)
	}
	close(release)
	answer(<-sent)
	go func() {
		_, err := s.call(base, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		done <- err
	}()
	select {
	case id := <-sent:
		answer(id)
	case err := <-done:
		t.Fatal("the session retired after a cancel past the write", err)
	}
	if err := <-done; err != nil {
		t.Fatal("the command after the abandoned one", err)
	}
}

// A caller that stops waiting while its request's write has not returned
// retires the session: the application is not reading, and the frame is
// partial. OA then starts the application again.
func TestOwnedApplicationSessionCancelDuringBlockedWriteRetires(t *testing.T) {
	s, server := ownedSessionFixture(t, nil)
	ownedFixtureInitialize(t, s, server, "2025-11-25")
	base, stopBase := testWaitContext(t, t.Context())
	defer stopBase()
	ctx, cancel := context.WithCancel(base)
	done := make(chan error, 1)
	go func() {
		_, err := s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		done <- err
	}()
	// The application reads the frame's length and then stops reading: the
	// write is in progress and the rest of the frame stays unsent.
	header := make([]byte, 4)
	if _, err := io.ReadFull(server, header); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, errOwnedApplicationUncertain) {
		t.Fatal("a cancel during a blocked write did not retire the session", err)
	}
	select {
	case <-s.done:
	default:
		t.Fatal("the session stayed open after a partial write")
	}
}
