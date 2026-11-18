//go:build windows

package main

import (
	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// The update from 0.9.0: our Codex helper registered from the per-account
// folder as 0.9.0's Panel did, with its codex-v1 recipe and no receive rule,
// and a sender the person allowed to start it. The runtime starts, the
// signed machine image with its wake declaration is placed, and discovery
// moves the name to it through the vouch for our names. A message to the
// helper's closed chat wakes it with host tools limited and no question.
func TestStartPermitFrom090ContinuesAfterMove(t *testing.T) {
	startPermitFrom090AfterMove(t, from090Helper{app: "oa-codex-integration", title: "Codex", recipe: "codex-v1", limits: true}, from090Proof{})
}

// The same update for each of our helpers with its own declaration, proven:
// Claude limits the host's tools, Codex and OpenCode cannot. The 0.9.0
// permit is carried at the takeover, and the message wakes the closed chat
// with the chat's own settings and no question.
func TestCodexFrom090WakesWithItsOwnSettings(t *testing.T) {
	for _, helper := range []from090Helper{
		{app: "oa-codex-integration", title: "Codex", recipe: "codex-v1"},
		{app: "oa-claude-integration", title: "Claude", recipe: "claude-v1", limits: true},
		{app: "oa-opencode-integration", title: "OpenCode"},
	} {
		t.Run(helper.title, func(t *testing.T) { startPermitFrom090AfterMove(t, helper, from090Proof{standIn: true}) })
	}
}

// from090Helper is one of our helpers as 0.9.0 registered it: its name,
// title and start recipe, and whether its declaration limits the host's
// tools. A helper without a recipe had no start permit in 0.9.0; a message
// reaches its open chat.
type from090Helper struct {
	app, title, recipe string
	limits             bool
}

// from090Proof is how the runtime proves the helpers' declarations: not at
// all, through a stand-in for the release signature, or by developer, which
// makes the run an unsigned preview in the administrator-only install folder
// with Developer Mode on, proven by the runtime's own rule.
type from090Proof struct {
	standIn   bool
	developer func(*testing.T)
}

func (p from090Proof) proven() bool { return p.standIn || p.developer != nil }

func startPermitFrom090AfterMove(t *testing.T, helper from090Helper, proof from090Proof) {
	t.Helper()
	app := helper.app
	if proof.developer != nil {
		proof.developer(t)
	}
	run, root := newIntegrationRun(t)
	proven := proof.proven()
	if proof.standIn {
		run.d.panelProof = func(context.Context, string) error { return nil }
		// The trust anchor stands in for the release signature on the images.
		run.d.imageTrust = func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }
	}
	if !proven {
		run.d.imageTrust = func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }
	}
	agent1478Attach(t, run.selfRegisteredRun)
	ctx := run.ctx
	r := run.f.a.rights
	policy := r.policy
	for _, action := range []string{ActionApplicationMessage, grants.ApplicationMessageStartAction, grants.ApplicationMessageFullToolsAction, grants.ApplicationReceiveAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	run.d.messageStartProfile = recipeStartStandIn(func(context.Context, wire.ApplicationDescriptor, startprofile.Profile) error { return nil })
	run.d.messageStartSession = func() (string, error) { return "windows:1", nil }

	// 0.9.0's records: the integration's helper and the sender, each
	// registered by the Panel and kept by the person.
	folder := t.TempDir()
	profile := startprofile.Profile{Name: helper.recipe, Context: "ctx", Folder: folder, StateDir: folder, CLIFileID: "inert-fixture", Model: "inert-fixture", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 1}
	old := perAccountHelper(t, app)
	if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("0.9.0 helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	var activation *wire.ApplicationActivationRecipe
	if helper.recipe != "" {
		activation = &wire.ApplicationActivationRecipe{Arguments: profile.Arguments(), Readiness: wire.ApplicationInterface{Name: "messages", Protocol: "mcp", Contract: "fixture/messages@1"}, ReadinessTimeoutMs: 100}
	}
	if got := run.d.register(ctx, run.f.panel, wire.ApplicationDescriptor{Name: app, Title: helper.title, Program: old, Activation: activation}); got.Outcome != wire.ApplicationOutcomeApplied {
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
	if helper.recipe != "" {
		target, err := run.d.prepareMessageStart(ctx, app)
		if err != nil {
			t.Fatal(err)
		}
		var image applicationAgentImage
		source := run.d.currentAgentEnrollmentImage(ctx, "sender", &image)
		if err := policy.Set(senderSubject, grants.ApplicationMessageStartAction, earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, image), target, messageStartWording()), true); err != nil {
			t.Fatal(err)
		}
	}

	// The 0.9.1 runtime starts: the upgrade pass names the receiver, and
	// discovery's takeover carries the start answers.
	if err := run.d.upgradeReceiverGrants(ctx, r.permitReceiverOnUpgrade); err != nil {
		t.Fatal(err)
	}
	run.wireNamePending(t)
	run.d.takeOverName = r.takeOverName
	r.startCarries = func(ctx context.Context, name string) ([]rights.RuleCarry, error) {
		return run.d.startCarries(ctx, r, name)
	}

	// The machine image with its wake declaration is placed.
	manifest, panel := exampleIntegrationDocumentsNamed(t, app)
	if !helper.limits {
		panel = bytes.ReplaceAll(panel, []byte(`"limits_host_tools": true`), []byte(`"limits_host_tools": false`))
	}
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
		run.d.mu.RLock()
		e, f := run.d.v3.entries[app], run.d.v3.files[app]
		run.d.mu.RUnlock()
		t.Fatalf("the placed image's wake declaration is not kept: state %q program %q panel %v", e.State, f.Source.Program, f.Panel != nil)
	}

	if got := policy.ReadRule(senderSubject, grants.ApplicationMessageStartAction, messageStartResource(app)); helper.recipe != "" && (got.Record == nil || !got.Record.Rule.Permit) {
		t.Fatalf("the 0.9.0 permit was not carried: %+v", got)
	}
	// A message to the integration's closed chat.
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	plug := &exampleIntegrationHelper{version: "1.2", app: app}
	hctx, cancel := context.WithCancel(ctx)
	h := &applicationsHost{directory: run.d, messages: store, messageRights: r, ctx: hctx, cancel: cancel, integrations: plug, report: func(err error) { t.Log(err) }}
	t.Cleanup(func() {
		cancel()
		h.personStops.Wait()
	})
	asked := 0
	r.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	chat, err := store.contextForChat(ctx, run.d.owner, moved.Program, "chat-1", &msg.ChatBinding{ChatID: "chat-1", ChatTitle: "Plan"})
	if err != nil {
		t.Fatal(err)
	}
	actor := messageActor{Account: r.owner, Program: sender, Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:" + app, Context: chat, Kind: msg.KindQuestion, Subject: "question", Body: "private body",
		IdempotencyKey: "question-a", ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
	if got := store.accept(ctx, actor, moved.Program, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	if helper.recipe == "" {
		if state := agentEnrollmentState(t, run, app); state != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("the helper is not enrolled after the update: %s", state)
		}
		page := store.bodyPage(ctx, r.owner, moved.Program, chat, "installed-helper", "", messagesPermitted(t, store, actor, moved.Program, chat))
		if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 {
			t.Fatalf("the message did not reach the open chat: %+v", page)
		}
		if open := run.f.a.book.List(true); asked != 0 || len(open) != 0 {
			t.Fatalf("the update asked the person: %d %v", asked, open)
		}
		return
	}
	key := store.key(actor, request.IdempotencyKey)
	rec, err := store.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.progressMessageStartSettled(ctx, key, rec); err != nil {
		t.Fatal(err)
	}
	// The carried permit starts the closed chat with no question. Only a
	// signed runtime proves the declaration that limits the host's tools, so
	// here the wake stays off; it never runs with the host unlimited.
	target, err := run.d.prepareMessageStart(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	consent, err := h.captureMessageStartConsent(ctx, rec, target)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.decide(ctx, consent.subject, grants.ApplicationMessageStartAction, consent.resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the carried permit does not start the chat: %+v", got)
	}
	last, ok := run.d.integrationWakes.last(app, "sender")
	if proven {
		if calls := plug.calls(); asked != 0 || len(calls) != 1 || calls[0].LimitHostTools != helper.limits || !ok || !last.on {
			t.Fatalf("the closed chat: asked %d, wake calls %v, wake %+v", asked, calls, last)
		}
		if fullTools := r.decide(ctx, moved, grants.ApplicationMessageFullToolsAction, "app:sender"); fullTools.Outcome == rwire.DecisionOutcomePermitted {
			t.Fatal("the kept wake wrote a full-tools rule")
		}
		if open := run.f.a.book.List(true); len(open) != 0 {
			t.Fatalf("the update asked the person: %v", open)
		}
		return
	}
	if calls := plug.calls(); asked != 0 || len(calls) != 0 || !ok || last.on {
		t.Fatalf("the closed chat: asked %d, wake calls %v, wake %+v", asked, calls, last)
	}
	// The takeover carried a 0.9.0 codex-v1 permit, so its entry stays; an
	// unproven declaration removes nothing, and the entry does not wake a
	// receiver that declares it limits host tools.
	if entries := keptWakeEntries(t, r); len(entries) != 1 {
		t.Fatalf("kept-wake entries %+v", entries)
	}
}
