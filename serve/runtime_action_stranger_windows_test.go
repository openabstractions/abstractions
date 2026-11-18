//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	appmodel "github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// An integration the core does not name, registered through the real
// applications@3 registry with an unsigned Panel manifest that declares
// states_turn_start, is offered the answering path: the runtime raises the
// pair question, the person allows it in the test, and the integration's
// chat answers in a turn its helper reported as the person's. A turn it did
// not report answers nothing.
func TestStrangerIntegrationAnswersAfterAllow(t *testing.T) {
	exe := testProgram(t)
	images := t.TempDir()
	answeringImage, askingImage := filepath.Join(images, "native-agent.exe"), filepath.Join(images, "asking-agent.exe")
	copyAgentImage(t, exe, answeringImage)
	copyAgentImage(t, exe, askingImage)
	run, _ := messages1608FixtureImage(t, answeringImage)
	enrollNativeAgent(t, run, "asking-agent", askingImage)
	a := run.f.a
	a.rights.applications = run.d
	if err := a.rights.policy.RegisterAction(grants.ApplicationMessageFullToolsAction); err != nil {
		t.Fatal(err)
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	if _, err := a.rights.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal(err)
	}
	var activity []string
	run.d.activity = func(event, line string, _ map[string]string) { activity = append(activity, line) }

	// The integration's declaration: an unsigned image, no release proof.
	declared := filepath.Join(t.TempDir(), "native-agent-panel.exe")
	app := registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: "drafts-helper", Title: "Drafts assistant",
		Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
			{Name: "host.connect", Class: appmodel.CommandClassEdit}}}})
	panel := registrationwire.EncodePanelManifest(&registrationwire.PanelManifest{Name: "drafts-helper",
		Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{{ID: "assistant", Title: "Assistant", Kind: registrationwire.PanelSectionKindAgent}}},
		Wake:  &registrationwire.AgentWake{LimitsHostTools: true, StatesTurnStart: true}})
	if err := os.WriteFile(declared, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(declared)}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, declared, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool { return approvalAnswerer(run.ctx, run.d, "drafts-helper") })
	// The live chats below run as the fixture's enrolled native-agent; it
	// answers with drafts-helper's registered declaration.
	answerer := approvalAnswerer
	approvalAnswerer = func(ctx context.Context, d *applicationDirectory, application string) bool {
		return application == "native-agent" && answerer(ctx, d, "drafts-helper")
	}
	t.Cleanup(func() { approvalAnswerer = answerer })

	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a.rights.messageThreads = store.threads
	a.rights.approvalWake = func(context.Context, string, string, approvalWakeRow) bool { return true }
	openLiveChat(t, run, "asking-agent", "ask", askingImage)
	late := openLiveChat(t, run, "native-agent", "late", answeringImage)
	answering, ok := run.d.openChat(run.ctx, run.f.answerer.Account, "native-agent", "late")
	if !ok {
		t.Fatal("no live answering chat")
	}
	asking, ok := run.d.openChat(run.ctx, run.f.answerer.Account, "asking-agent", "ask")
	if !ok {
		t.Fatal("no live asking chat")
	}
	if err := store.noteThread(run.ctx, answering.subject.Account, messageChat{Program: "app:native-agent", Context: "late"}, messageChat{Program: "app:asking-agent", Context: "ask"}, 10); err != nil {
		t.Fatal(err)
	}

	// The runtime asks the person whether the integration may answer, and
	// the person allows it.
	a.askActionPair(run.ctx, asking, "ask")
	pair := ""
	eventuallyInTest(t, "the pair question", func() bool {
		entries, _, err := a.book.ApplicationHistoryScoped()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if p, action, resource, ok := asks.FirstUse(e.Record.Key, e.Record.About, e.Record.Text); ok && e.Record.Pending() &&
				action == asks.AnswerAction && resource == "app:asking-agent" && oasetup.SamePrograms(p, answering.subject.Program) {
				pair = e.Record.ID
			}
		}
		return pair != ""
	})
	before := run.f.revision(t)
	answer(t, run.f, pair, "allow")
	if edit, err := a.applyOperatorAllow(run.ctx, run.f.panel, before, pair, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("the person's Allow was not saved", edit, err)
	}

	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage),
		Action: &askswire.ActionApproval{Context: "ask"}}
	peer, err := late.Peer()
	if err != nil {
		t.Fatal(err)
	}
	answers := func() bool {
		_, err := a.authorizeActionAnswerer(run.ctx, peer, "late", c, false)
		return err == nil
	}
	if answers() {
		t.Fatal("a turn the helper did not report answered")
	}
	owner := &messagesReceiver{host: &applicationsHost{directory: run.d, messages: store}, call: late, ctx: run.ctx}
	if out, err := owner.PersonTurn(answering.instance, "late"); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	if !answers() {
		t.Fatal("the person's reported turn cannot answer after the Allow")
	}
	a.actionAnswered(run.ctx, peer, "late", c, asks.ActionApprovalOnce)
	if len(activity) == 0 || !strings.HasSuffix(activity[len(activity)-1], "You started "+run.d.messageApplicationTitle(run.ctx, "native-agent")+"'s turn.") {
		t.Fatal("Activity does not name the person's start", activity)
	}
}
