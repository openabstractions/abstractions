//go:build windows

package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Gate run 2026-12-06 (TestPresenceLoadThirteenHelpersOfOneProgram): under
// load, a Prepare answered discovery_incomplete while other chats of the
// program were still opening. A Prepare that starts while the receiver's
// discovery runs waits for that discovery to end, then restarts on every
// chat that opens between its two reads, and resolves the discovered chat.
func TestPrepareDuringDiscoveryWaitsForItAndOpeningChats(t *testing.T) {
	f := messagesDiscoveryFixture(t)
	owner := f.run.d.owner
	discoveredChat := f.store.chatContextName(owner, f.otherProgram, "thread-discovered")
	entered, gate := make(chan struct{}), make(chan struct{})
	var released atomic.Bool
	discovery := newMessageDiscovery(t.Context(), func(ctx context.Context, application string) ([]applicationAttachSession, error) {
		if application != "other-agent" {
			return nil, nil
		}
		close(entered)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []applicationAttachSession{{Context: discoveredChat, Chat: "thread-discovered", Folder: "work", Updated: 1}}, nil
	}, nil)
	d := f.run.d
	d.messageAttachSessions = func(ctx context.Context, application string) ([]applicationAttachSession, error) {
		return discovery.sessions(ctx, application, false), nil
	}
	d.messageAttachRefresh = func(ctx context.Context, application string) []applicationAttachSession {
		return discovery.sessions(ctx, application, true)
	}
	d.messageAttachWarm, d.messageAttachCurrent = discovery.warm, discovery.current
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, "app:other-agent", true); err != nil {
		t.Fatal(err)
	}
	// Once discovery ends, each of the next six listing reads opens one more
	// chat of the receiving program: three restarts in a row, one more than
	// a fixed attempt count allowed.
	opened := 0
	previous := d.messageStartProfile
	d.messageStartProfile = func(ctx context.Context, descriptor wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		if descriptor.Name == "other-agent" && released.Load() && opened < 6 {
			opened++
			messagesStateOpen(t, f, f.other, "other-agent", fmt.Sprintf("late-%d", opened))
		}
		if previous != nil {
			return previous(ctx, descriptor)
		}
		return applicationMessageStartRequest{}, fmt.Errorf("no fixture start profile")
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	type answer struct {
		out msg.PrepareResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := sender.Prepare(instance, "source", msg.PrepareRequest{Receiver: "app:other-agent", Context: discoveredChat, Body: "during discovery"})
		done <- answer{out, err}
	}()
	select {
	case <-entered:
	case got := <-done:
		t.Fatal("Prepare answered before discovery ran", got.out, got.err)
	}
	released.Store(true)
	close(gate)
	got := <-done
	if got.err != nil || got.out.Outcome != msg.OutcomePage || got.out.SendRequest == nil || got.out.SendRequest.Context != discoveredChat {
		t.Fatal("Prepare during discovery did not resolve the discovered chat", got.out, got.err, opened)
	}
	if opened != 6 {
		t.Fatal("the listing did not restart on every opened chat", opened)
	}
}
