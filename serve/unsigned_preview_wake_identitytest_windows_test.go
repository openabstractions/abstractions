//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// unsignedPreviewHelpers are our three helpers with their declarations:
// Claude limits the host's tools, Codex and OpenCode cannot.
var unsignedPreviewHelpers = []from090Helper{
	{app: "oa-codex-integration", title: "Codex", recipe: "codex-v1"},
	{app: "oa-claude-integration", title: "Claude", recipe: "claude-v1", limits: true},
	{app: "oa-opencode-integration", title: "OpenCode"},
}

// The update from 0.9.0 to an unsigned preview installed in the
// administrator-only folder with Developer Mode on: the runtime's own rule
// proves each helper's declaration, and a message wakes the chat the person
// allowed at once, with no question.
func TestUnsignedPreviewFrom090WakesAllowedChats(t *testing.T) {
	for _, helper := range unsignedPreviewHelpers {
		t.Run(helper.title, func(t *testing.T) {
			startPermitFrom090AfterMove(t, helper, from090Proof{developer: developerMachineForTest})
		})
	}
}

// The update from .48, which had carried the 0.9.0 start permit for the
// kept wake, to an unsigned preview in the administrator-only folder with
// Developer Mode on: the declaration counts as proven, the first message
// wakes the allowed chat at the helper's own level, and nobody is asked.
func TestUnsignedPreviewFrom48WakesAllowedChats(t *testing.T) {
	for _, helper := range unsignedPreviewHelpers {
		t.Run(helper.title, func(t *testing.T) {
			f, asked := unsignedPreviewFrom48(t, helper)
			key, rec, _ := f.send(0)
			if err := f.h.progressMessageStartSettled(f.run.ctx, key, rec); err != nil {
				t.Fatal(err)
			}
			f.wokeOnce(t, helper)
			f.askedNobody(t, *asked)
		})
	}
}

// A proof read that cannot finish for a moment, here because another
// program holds the helper's image without sharing it, decides nothing:
// the start is tried again, nobody is asked, and the next try wakes the
// chat.
func TestUnsignedPreviewProofReadFailureTriesAgain(t *testing.T) {
	helper := unsignedPreviewHelpers[0]
	f, asked := unsignedPreviewFrom48(t, helper)
	// The stand-in answers as the proof does while the image is held.
	var held atomic.Bool
	held.Store(true)
	f.run.d.panelProof = func(context.Context, string) error {
		if held.Load() {
			return windows.ERROR_SHARING_VIOLATION
		}
		return nil
	}
	key, rec, _ := f.send(0)
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, rec); err == nil || !strings.Contains(err.Error(), "could not be proven now") {
		t.Fatalf("a start whose proof could not be read: %v", err)
	}
	f.askedNobody(t, *asked)
	if calls := f.helper.calls(); len(calls) != 0 {
		t.Fatalf("the chat woke without a proof: %v", calls)
	}
	held.Store(false)
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, rec); err != nil {
		t.Fatal(err)
	}
	f.wokeOnce(t, helper)
	f.askedNobody(t, *asked)
}

// unsignedPreviewFlow is the example wake flow of one helper on an
// unsigned preview.
type unsignedPreviewFlow struct{ *exampleWakeFlow }

// unsignedPreviewFrom48 is helper's wake flow with .48's records: the
// sender's 0.9.0 permit and its carry to the current form, labelled for the
// kept wake. The runtime is then the unsigned preview, and asked counts the
// questions the runtime would put to the person.
func unsignedPreviewFrom48(t *testing.T, helper from090Helper) (unsignedPreviewFlow, *int) {
	t.Helper()
	app, panel := exampleIntegrationDocumentsNamed(t, helper.app)
	if !helper.limits {
		panel = bytes.ReplaceAll(panel, []byte(`"limits_host_tools": true`), []byte(`"limits_host_tools": false`))
	}
	f := newExampleWakeFlowNamed(t, "", helper.app, app, panel)
	p := f.policy.policy
	f.policy.kept()
	sender := rwire.Subject{Account: f.actor.Account, Program: f.actor.Program}
	current := messageStartResource(helper.app)
	earlier := messageStartResourceWorded("receiver-090", "earlier")
	if err := p.Set(sender, grants.ApplicationMessageStartAction, earlier, true); err != nil {
		t.Fatal(err)
	}
	carry := rights.RuleCarry{Subject: sender, Action: grants.ApplicationMessageStartAction, To: current, Blocks: []string{earlier}, Permits: []string{earlier}, Label: keptWakeLabelFor(f.program)}
	if _, err := p.CarryRules(f.run.ctx, []rights.RuleCarry{carry}, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	developerMachineForTest(t)
	if declared, ok := f.run.d.keptIntegrationWake(f.run.ctx, helper.app); !ok || !declared.proven {
		t.Fatalf("the preview does not prove %s's declaration: %+v %v", helper.title, declared, ok)
	}
	asked := new(int)
	f.h.messageRights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		*asked++
		return "pending"
	}
	return unsignedPreviewFlow{f}, asked
}

// wokeOnce checks that the chat woke once, at the helper's own level.
func (f unsignedPreviewFlow) wokeOnce(t *testing.T, helper from090Helper) {
	t.Helper()
	calls := f.helper.calls()
	last, ok := f.run.d.integrationWakes.last(helper.app, f.actor.Application)
	if len(calls) != 1 || calls[0].LimitHostTools != helper.limits || !ok || !last.on {
		t.Fatalf("the allowed chat: wake calls %v, wake %+v", calls, last)
	}
}

// askedNobody checks that no question was put to the person.
func (f unsignedPreviewFlow) askedNobody(t *testing.T, asked int) {
	t.Helper()
	if open := f.run.f.a.book.List(true); asked != 0 || len(open) != 0 {
		t.Fatalf("the update asked the person: %d %v", asked, open)
	}
}
