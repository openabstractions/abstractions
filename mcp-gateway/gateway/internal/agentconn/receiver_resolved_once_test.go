package agentconn

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

func resolvedOnceBackend(probe *messagesProbe, permission *recordedAccessIntents, answered bool) *messagesBackend {
	b := &messagesBackend{contextName: "codex-chat", instance: "codex-instance", agentNames: newLiveAgentNames(),
		permission: func(context.Context) (*askswire.PermissionApplicationClient, error) { return permissionClientOver(permission), nil },
		native: func(context.Context) (nativeMessages, error) {
			return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: probe}), nil
		}}
	b.agentNames.answered.Store(answered)
	return b
}

// On a runtime that resolves receiver words, oa_messages_request_access asks
// Prepare once and requests the permission for the
// app Prepare names.
func TestRequestAccessUsesTheNamePrepareResolves(t *testing.T) {
	for _, word := range []string{"claude", "Claude", "Claude Code"} {
		probe := &messagesProbe{prepareResult: wire.PrepareResult{Outcome: wire.OutcomeForbidden, Reason: "access:oa-claude-integration"}}
		permission := &recordedAccessIntents{answer: askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}}
		b := resolvedOnceBackend(probe, permission, true)
		if _, err := b.MessagesRequestAccess(t.Context(), gateway.MessagesAccessInput{Receiver: word, IdempotencyKey: "same-operation"}); err != nil {
			t.Fatal(word, err)
		}
		// Where agent helpers have versioned images, the word reaches Prepare
		// as its helper's name.
		want := "app:" + word
		if nativecli.VersionedAgentImagesOn(runtime.GOOS) {
			want = "app:" + integrations.ReceiverOf(word)
		}
		if probe.prepareRequest.Receiver != want {
			t.Fatalf("%q: Prepare received %q, want %q", word, probe.prepareRequest.Receiver, want)
		}
		if len(permission.intents) != 1 || !strings.Contains(string(permission.intents[0].Selection.Selector.Target), `"oa-claude-integration"`) {
			t.Fatalf("%q: requested %v, want the app Prepare named", word, permission.intents)
		}
	}
}

// A runtime whose names read has not answered, as an older one, is not
// asked: the catalogue's receiver labels translate the word as before.
func TestRequestAccessOnAnOlderRuntimeKeepsTheCatalogueWords(t *testing.T) {
	for _, word := range []string{"Claude", "Codex", "OpenCode"} {
		probe := &messagesProbe{}
		permission := &recordedAccessIntents{answer: askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}}
		b := resolvedOnceBackend(probe, permission, false)
		if _, err := b.MessagesRequestAccess(t.Context(), gateway.MessagesAccessInput{Receiver: word, IdempotencyKey: "same-operation"}); err != nil {
			t.Fatal(word, err)
		}
		if probe.calls != 0 {
			t.Fatalf("%q: an older runtime was asked to resolve", word)
		}
		want := integrations.ReceiverOf(word)
		if want == word || len(permission.intents) != 1 || !strings.Contains(string(permission.intents[0].Selection.Selector.Target), `"`+want+`"`) {
			t.Fatalf("%q: requested %v, want %q", word, permission.intents, want)
		}
	}
}

// A Prepare that names no app leaves the word to the catalogue.
func TestAReceiverPrepareDoesNotNameFallsBackToTheCatalogue(t *testing.T) {
	probe := &messagesProbe{prepareResult: wire.PrepareResult{Outcome: wire.OutcomeUnavailable, Reason: "receiver_unavailable"}}
	b := resolvedOnceBackend(probe, &recordedAccessIntents{}, true)
	if got, want := gateway.ResolvedReceiver(t.Context(), b, "Codex"), integrations.ReceiverOf("Codex"); got != want || probe.calls != 1 {
		t.Fatalf("resolved %q after %d Prepare calls, want %q after one", got, probe.calls, want)
	}
	if got := gateway.ResolvedReceiver(t.Context(), b, "app:Pixel"); got != "Pixel" || probe.calls != 1 {
		t.Fatalf("app:Pixel resolved %q", got)
	}
}

// The names are read again each time the connection is admitted again.
func TestTheAgentNamesAreReadAgainAfterReadmission(t *testing.T) {
	var reads atomic.Int32
	read := func(context.Context) (wire.AgentApplications, error) {
		n := reads.Add(1)
		title := "Codex"
		if n > 1 {
			title = "Codex renamed"
		}
		return wire.AgentApplications{Outcome: wire.OutcomePage, AgentApplications: []wire.AgentApplication{{Program: "app:oa-codex-integration", Title: title}}}, nil
	}
	names := newLiveAgentNames()
	status := new(messagesInboxStatus)
	names.start(t.Context(), read)
	status.onReadmitted(names.admitted)
	names.within(t.Context())
	status.setInstance("first")
	if reads.Load() != 1 {
		t.Fatal("the first admission read again after a page answer", reads.Load())
	}
	status.setInstance("second")
	for reads.Load() < 2 || names.current().AgentTitles()[0] != "Codex renamed" {
		select {
		case <-t.Context().Done():
			t.Fatal("no read after readmission", reads.Load())
		default:
			runtime.Gosched()
		}
		names.mu.Lock()
		reading := names.reading
		names.mu.Unlock()
		if !reading && reads.Load() < 2 {
			t.Fatal("readmission started no read")
		}
	}
	if !names.runtimeResolves() {
		t.Fatal("a page answer does not mark the runtime as resolving")
	}
}

// A woken turn resolves a receiver word once: the refusal check and the
// prepare of its send share the name, and Prepare receives that name.
func TestAWokenTurnResolvesItsReceiverWordOnce(t *testing.T) {
	probe := &messagesProbe{prepareResult: wire.PrepareResult{Outcome: wire.OutcomeForbidden, Reason: "access:oa-claude-integration"}}
	b := resolvedOnceBackend(probe, &recordedAccessIntents{}, true)
	b.replyOnly = new(gateway.ReplyOnlyTurn)
	b.replyOnly.Begin([]string{"app:sender"})
	if !b.replyOnly.Active() {
		t.Fatal("the turn is not active")
	}
	if got := b.resolvedReceiverWord(t.Context(), "Claude Code"); got != "app:oa-claude-integration" {
		t.Fatal("refusal check resolved", got)
	}
	if _, err := b.MessagesPrepare(t.Context(), gateway.MessagesPrepareInput{Receiver: "Claude Code", Body: "body"}); err != nil {
		t.Fatal(err)
	}
	if probe.calls != 2 || probe.prepareRequest.Receiver != "app:oa-claude-integration" {
		t.Fatalf("%d Prepare calls, last receiver %q; want one resolution and one prepare for the resolved name", probe.calls, probe.prepareRequest.Receiver)
	}
}

// The five words the earlier helper reached its agents by reach Prepare as
// each runtime resolves them: the word as written for a runtime whose names
// read answered, the helper's name for an older one.
func TestTheFiveAgentWordsReachPrepareOnBothRuntimes(t *testing.T) {
	for _, word := range []string{"claude", "Claude", "Claude Code", "Codex", "OpenCode"} {
		helper := integrations.ReceiverOf(word)
		if helper == word || !strings.HasPrefix(helper, "oa-") {
			t.Fatalf("%q has no catalogue helper name: %q", word, helper)
		}
		for _, newer := range []bool{true, false} {
			probe := &messagesProbe{prepareResult: wire.PrepareResult{Outcome: wire.OutcomeForbidden, Reason: "access:" + helper}}
			b := resolvedOnceBackend(probe, &recordedAccessIntents{}, newer)
			out, err := b.MessagesPrepare(t.Context(), gateway.MessagesPrepareInput{Receiver: word, Body: "body"})
			want := "app:" + helper
			if newer && !nativecli.VersionedAgentImages() {
				want = "app:" + word
			}
			if err != nil || out.Outcome != "forbidden" || probe.prepareRequest.Receiver != want {
				t.Fatalf("%q, newer runtime %v: Prepare received %q (%v %v), want %q", word, newer, probe.prepareRequest.Receiver, out, err, want)
			}
		}
	}
}

// On macOS and Linux a catalogue word goes as its helper's name to every
// runtime; any other word goes as written once the runtime resolves words.
func TestOnMacOSACatalogueWordKeepsItsHelperName(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, word := range []string{"claude", "Claude", "Claude Code", "Codex", "OpenCode", "codex", "opencode"} {
			if got := prepareWord(word, true, goos); got != integrations.ReceiverOf(word) {
				t.Errorf("%s: %q went as %q, want %q", goos, word, got, integrations.ReceiverOf(word))
			}
		}
		if got := prepareWord("Pixel Pal", true, goos); got != "Pixel Pal" {
			t.Errorf("%s: Pixel Pal went as %q", goos, got)
		}
	}
	if got := prepareWord("Claude", true, "windows"); got != "Claude" {
		t.Errorf("windows: Claude went as %q", got)
	}
}
