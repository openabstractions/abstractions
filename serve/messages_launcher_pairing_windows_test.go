//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// fixtureBoxPairing makes the catalogue list a box app "fixture" whose
// roster connector is oa-fixture-integration, until the test ends.
func fixtureBoxPairing(t *testing.T) {
	saved := catalogueBoxOf
	catalogueBoxOf = func(helper string) (string, bool) {
		if helper == "oa-fixture-integration" {
			return "fixture", true
		}
		return saved(helper)
	}
	t.Cleanup(func() { catalogueBoxOf = saved })
}

// A launcher chat follows the box pairing, whatever the app is called: a
// send to the closed roster chat of a box's connector answers
// receiver_closed with the chat's title, and an app with no box keeps
// ordinary chat contexts.
func TestLauncherChatFollowsTheBoxPairing(t *testing.T) {
	fixtureBoxPairing(t)
	const connector = "oa-fixture-integration"
	if !boxRosterConnector(connector, nil) || boxRosterConnector("fixture-without-box", nil) {
		t.Fatal("the predicate does not follow the pairing")
	}
	f := messagesObserveFixtureNamed(t, connector, connector+".exe")
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "fixture chat", Title: "Fixture build"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	name := f.store.chatContextName(account, program, chats[0].VendorChat)
	plain := msg.SendRequest{To: "app:fixture-without-box", Context: name}
	if f.store.requestToLauncherChat(t.Context(), &plain) {
		t.Fatal("an app with no box reads as a launcher chat")
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := msg.SendRequest{To: "app:" + connector, Context: name, Kind: msg.KindNote,
		Body: "to a closed chat", IdempotencyKey: "one", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
	out, err := sender.Send(instance, "source", request)
	if err != nil || out.Outcome != msg.OutcomeSent || !out.ReceiverWatching || out.Reason != "receiver_closed" || out.ChatTitle != "Fixture build" {
		t.Fatal(out, err)
	}
}

// An app the catalogue does not list counts as a launcher app while its own
// registration declares a box. When the registration ends or the person
// turns it off, its waiting message stays, and after it comes back the same
// message answers again, once. A catalogue app cannot claim a box through
// its own registration.
func TestLauncherChatFollowsTheAppsOwnRegisteredBox(t *testing.T) {
	const app = "fixture-own-box"
	if boxRosterConnector("opencode", func(string) bool { return true }) {
		t.Fatal("a catalogue box app claimed launcher chats through its own registration")
	}
	f := messagesObserveFixtureNamed(t, app, app+".exe")
	var registered atomic.Bool
	registered.Store(true)
	f.store.registeredBox = func(_ context.Context, name string) bool { return name == app && registered.Load() }
	if f.store.launcherApp(t.Context(), "another-app") {
		t.Fatal("an app without a registered box reads as a launcher app")
	}
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "own chat", Title: "Own build"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	name := f.store.chatContextName(account, program, chats[0].VendorChat)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := msg.SendRequest{To: "app:" + app, Context: name, Kind: msg.KindNote,
		Body: "to a closed chat", IdempotencyKey: "one", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
	// A stop after the marker and before the record leaves no message, and
	// the same send accepted again is whole.
	f.store.boundary = func(at string) error {
		if at == "launcher_marked" {
			return errors.New("stopped")
		}
		return nil
	}
	if stopped, err := sender.Send(instance, "source", request); err == nil && stopped.Outcome == msg.OutcomeSent {
		t.Fatal("a send stopped before its record was sent", stopped)
	}
	f.store.boundary = nil
	first, err := sender.Send(instance, "source", request)
	if err != nil || first.Outcome != msg.OutcomeSent || first.Reason != "receiver_closed" || first.ChatTitle != "Own build" {
		t.Fatal(first, err)
	}

	registered.Store(false)
	if f.store.requestToLauncherChat(t.Context(), &request) {
		t.Fatal("an app whose registration ended still reads as a launcher app")
	}
	kept, keptKey, err := f.store.readByID(f.run.ctx, first.MessageID)
	if err != nil || kept == nil || kept.Acked {
		t.Fatalf("the waiting message did not stay: %+v, %v", kept, err)
	}
	if launcher, err := f.store.recordToLauncherChat(f.run.ctx, keptKey, kept, &request); err != nil || !launcher {
		t.Fatalf("the stored message changed its kind with the registration: %v %v", launcher, err)
	}

	registered.Store(true)
	again, err := sender.Send(instance, "source", request)
	if err != nil || again.MessageID != first.MessageID || again.Reason != "receiver_closed" {
		t.Fatal(again, err)
	}
}

// Sends refused after their launcher marker leave no marker, and a marker
// whose send stopped before its record goes with retention after the grace.
func TestRefusedLauncherSendsLeaveNoMarker(t *testing.T) {
	const app = "fixture-own-box"
	f := messagesObserveFixtureNamed(t, app, app+".exe")
	f.store.registeredBox = func(_ context.Context, name string) bool { return name == app }
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "own chat", Title: "Own build"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	name := f.store.chatContextName(account, program, chats[0].VendorChat)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	f.store.boundary = func(at string) error {
		if at == "before_record" {
			return errors.New("refused")
		}
		return nil
	}
	for i := range 50 {
		request := msg.SendRequest{To: "app:" + app, Context: name, Kind: msg.KindNote, Body: "refused",
			IdempotencyKey: fmt.Sprintf("refused-%d", i), ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
		if out, err := sender.Send(instance, "source", request); err == nil && out.Outcome == msg.OutcomeSent {
			t.Fatal("a refused send was sent", out)
		}
	}
	f.store.boundary = nil
	markers := func() []string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(f.store.dir, "states", "*"+messageLauncherMarkerSuffix))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if left := markers(); len(left) != 0 {
		t.Fatalf("refused sends left %d markers", len(left))
	}
	key, token := strings.Repeat("a", 64), strings.Repeat("b", 48)
	if err := f.store.markLauncherMessage(f.run.ctx, key, token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.collectRetained(f.run.ctx, time.Now(), markerGrace); err != nil {
		t.Fatal(err)
	}
	if len(markers()) != 1 {
		t.Fatal("retention removed a marker inside its grace")
	}
	if _, err := f.store.collectRetained(f.run.ctx, time.Now().Add(markerGrace+markerGrace), markerGrace); err != nil {
		t.Fatal(err)
	}
	if left := markers(); len(left) != 0 {
		t.Fatalf("a stopped send's marker stayed: %v", left)
	}
}

// markerGrace is the retention grace the marker test passes; the test moves
// its clock to one side or the other of it and waits on nothing.
const markerGrace = time.Hour

// A message that an older runtime queued for an app with its own registered
// box, before launcher markers existed, reads as a launcher chat.
func TestLauncherChatOfAnUnmarkedRecordFollowsTheOwnRegisteredBox(t *testing.T) {
	const app = "fixture-own-box"
	f := messagesObserveFixtureNamed(t, app, app+".exe")
	f.store.registeredBox = func(_ context.Context, name string) bool { return name == app }
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "own chat", Title: "Own build"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := msg.SendRequest{To: "app:" + app, Context: f.store.chatContextName(account, program, chats[0].VendorChat), Kind: msg.KindNote,
		Body: "queued by an older runtime", IdempotencyKey: "one", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
	sent, err := sender.Send(instance, "source", request)
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent, err)
	}
	kept, key, err := f.store.readByID(f.run.ctx, sent.MessageID)
	if err != nil || kept == nil {
		t.Fatal(kept, err)
	}
	if err := os.Remove(f.store.launcherMarkerPath(key, kept.Token)); err != nil {
		t.Fatal(err)
	}
	if launcher, err := f.store.recordToLauncherChat(f.run.ctx, key, kept, &request); err != nil || !launcher {
		t.Fatalf("an unmarked record to an own registered box read as an ordinary chat: %v %v", launcher, err)
	}
}
