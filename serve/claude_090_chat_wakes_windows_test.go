//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// The update from 0.9.0 for Claude: our Claude helper registered from the
// per-account folder with its claude-v1 recipe, a chat of it retained there,
// and a sender the person allowed to start it. The 0.9.1 integration's
// signed image is placed and discovery moves the name to it. A message to
// the retained chat wakes it through the integration's wake verb with the
// chat's own record, and the recipe never runs: the chat is found under the
// integration's program.
func TestClaude090ChatWakesThroughTheIntegration(t *testing.T) {
	claude090Chat(t, true)
}

// The same update before the integration's image is placed, or when its
// package failed to install: the runtime composes no recipe start, so the
// message to the retained chat waits there, unread and unacknowledged, and
// the sender's inbox list shows the chat as queued. The person's start
// permit stays as 0.9.0 stored it.
func TestClaude090ChatWaitsWithoutTheIntegration(t *testing.T) {
	claude090Chat(t, false)
}

func claude090Chat(t *testing.T, placed bool) {
	const app = "oa-claude-integration"
	run, root := newIntegrationRun(t)
	run.d.panelProof = func(context.Context, string) error { return nil }
	run.d.imageTrust = func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }
	agent1478Attach(t, run.selfRegisteredRun)
	ctx := run.ctx
	r := run.f.a.rights
	policy := r.policy
	for _, action := range []string{ActionApplicationMessage, grants.ApplicationMessageStartAction, grants.ApplicationMessageFullToolsAction, grants.ApplicationReceiveAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	recipeStarts := 0
	run.d.messageStartProfile = recipeStartStandIn(func(context.Context, wire.ApplicationDescriptor, startprofile.Profile) error {
		recipeStarts++
		return nil
	})
	run.d.messageStartSession = func() (string, error) { return "windows:1", nil }

	folder := t.TempDir()
	profile := startprofile.Profile{Name: "claude-v1", Context: "ctx", Folder: folder, StateDir: folder, CLIFileID: "inert-fixture", Model: "inert-fixture", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 1}
	old := perAccountHelper(t, app)
	if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("0.9.0 helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	activation := &wire.ApplicationActivationRecipe{Arguments: profile.Arguments(), Readiness: wire.ApplicationInterface{Name: "messages", Protocol: "mcp", Contract: "fixture/messages@1"}, ReadinessTimeoutMs: 100}
	if got := run.d.register(ctx, run.f.panel, wire.ApplicationDescriptor{Name: app, Title: "Claude", Program: old, Activation: activation}); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	sender := testProgram(t)
	agent1478Register(t, run.selfRegisteredRun, "sender", sender)
	for _, name := range []string{"sender", app} {
		agent1478Set(t, run.selfRegisteredRun, name, "", true)
		answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, name).ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, name, "enrolled")
	}
	senderSubject := rwire.Subject{Account: r.owner, Program: sender}
	if err := policy.Set(senderSubject, ActionApplicationMessage, "app:"+app, true); err != nil {
		t.Fatal(err)
	}
	target, err := run.d.prepareMessageStart(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	var image applicationAgentImage
	source := run.d.currentAgentEnrollmentImage(ctx, "sender", &image)
	if err := policy.Set(senderSubject, grants.ApplicationMessageStartAction, earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, image), target, messageStartWording()), true); err != nil {
		t.Fatal(err)
	}
	permit := earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, image), target, messageStartWording())
	// 0.9.0 retained a chat of its helper.
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := store.contextForChat(ctx, run.d.owner, identity.NormalizeSubjectProgram(old), "chat-1", &msg.ChatBinding{ChatID: "chat-1", ChatTitle: "Plan"})
	if err != nil {
		t.Fatal(err)
	}

	// The 0.9.1 runtime starts as runtime composition does: no recipe start,
	// and a start permit's earlier form read from the registered recipe.
	run.d.messageStartProfile = nil
	run.d.messageStartForm = messageStartRecipeForm(run.d.nativeStartSession)
	recipeStarts = 0
	if err := run.d.upgradeReceiverGrants(ctx, r.permitReceiverOnUpgrade); err != nil {
		t.Fatal(err)
	}
	run.wireNamePending(t)
	run.d.takeOverName = r.takeOverName
	run.d.chatCarry = store.carryChats
	r.startCarries = func(ctx context.Context, name string) ([]rights.RuleCarry, error) {
		return run.d.startCarries(ctx, r, name)
	}
	if !placed {
		claude090ChatWaits(t, run, store, old, chat, sender, permit)
		return
	}
	// The integration's image is placed.
	manifest, panel := exampleIntegrationDocumentsNamed(t, app)
	installed := filepath.Join(root, app, app+".exe")
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{manifest, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(ctx)
	moved := rwire.Subject{Account: r.owner, Program: identity.NormalizeSubjectProgram(installed)}
	if got := policy.ReadRule(moved, grants.ApplicationReceiveAction, "app:"+app); got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the name did not move to the placed image: %+v", got)
	}
	if _, ok := run.d.keptIntegrationWake(ctx, app); !ok {
		t.Fatal("the placed image's wake declaration is not kept")
	}
	rows, err := store.retainedChats(ctx, run.d.owner, moved.Program)
	found := false
	for _, row := range rows {
		found = found || row.Context == chat && row.Chat == "chat-1"
	}
	if err != nil || !found {
		t.Fatalf("the 0.9.0 chat %s is not found under the integration's program: %+v %v", chat, rows, err)
	}

	helper := &exampleIntegrationHelper{version: "1.2", app: app}
	hctx, cancel := context.WithCancel(ctx)
	h := &applicationsHost{directory: run.d, messages: store, messageRights: r, ctx: hctx, cancel: cancel, integrations: helper, report: func(err error) { t.Log(err) }}
	t.Cleanup(func() {
		cancel()
		h.personStops.Wait()
	})
	r.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string { return "pending" }
	actor := messageActor{Account: r.owner, Program: sender, Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:" + app, Context: chat, Kind: msg.KindQuestion, Subject: "question", Body: "private body",
		IdempotencyKey: "question-a", ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
	if got := store.accept(ctx, actor, moved.Program, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := store.key(actor, request.IdempotencyKey)
	rec, err := store.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.progressMessageStartSettled(ctx, key, rec); err != nil {
		t.Fatal(err)
	}
	h.messageStarts.wait()
	calls := helper.calls()
	if len(calls) != 1 || calls[0].Chat.ChatID != "chat-1" || calls[0].Context != chat || recipeStarts != 0 {
		rec, _ = store.readRecord(ctx, key)
		t.Fatalf("the retained chat: wake calls %+v, recipe starts %d, start %+v", calls, recipeStarts, rec.Start)
	}
}

// claude090ChatWaits sends to the retained chat of a 0.9.0 helper whose
// integration is not placed and checks that the message waits.
func claude090ChatWaits(t *testing.T, run *unsignedRun, store *messageStore, old, chat, sender, permit string) {
	const app = "oa-claude-integration"
	ctx := run.ctx
	r := run.f.a.rights
	program := identity.NormalizeSubjectProgram(old)
	if _, err := run.d.prepareMessageStart(ctx, app); err == nil {
		t.Fatal("a 0.9.0 helper without an integration has a start target")
	}
	helper := &exampleIntegrationHelper{version: "1.2", app: app}
	hctx, cancel := context.WithCancel(ctx)
	h := &applicationsHost{directory: run.d, messages: store, messageRights: r, ctx: hctx, cancel: cancel, integrations: helper, report: func(err error) { t.Log(err) }}
	t.Cleanup(func() {
		cancel()
		h.personStops.Wait()
	})
	r.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string { return "pending" }
	actor := messageActor{Account: r.owner, Program: sender, Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:" + app, Context: chat, Kind: msg.KindQuestion, Subject: "question", Body: "private body",
		IdempotencyKey: "question-a", ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
	if got := store.accept(ctx, actor, program, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := store.key(actor, request.IdempotencyKey)
	rec, err := store.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.progressMessageStartSettled(ctx, key, rec); err != nil {
		t.Fatal(err)
	}
	h.messageStarts.wait()
	rec, err = store.readRecord(ctx, key)
	if err != nil || rec == nil || rec.Acked || rec.Start != nil || len(helper.calls()) != 0 {
		t.Fatalf("the message did not wait: %+v %v", rec, err)
	}
	rows, err := store.retainedChats(ctx, r.owner, program)
	if err != nil || len(rows) != 1 || rows[0].Context != chat {
		t.Fatalf("the retained chat: %+v %v", rows, err)
	}
	if inbox := retainedChatInbox(app, rows[0]); *inbox.Reach != msg.InboxReachQueued {
		t.Fatalf("the sender's list: %+v", inbox)
	}
	senderSubject := rwire.Subject{Account: r.owner, Program: sender}
	if got := r.policy.ReadRule(senderSubject, grants.ApplicationMessageStartAction, permit); got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the 0.9.0 start permit did not stay: %+v", got)
	}
}
