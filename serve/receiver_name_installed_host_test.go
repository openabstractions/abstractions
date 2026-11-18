package main

import (
	"context"

	asks "github.com/openabstractions/abstraction-asks/go"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// declaredHostTestKey is the file identity the fake declaration holds.
const declaredHostTestKey = "declared-host-file"

// declareInstalledHost makes the installed integration's declaration answer
// name with host, as an integration folder an administrator installed does
// when its Panel manifest declares host and host carries its signer. The
// held file's identity is declaredHostTestKey.
func declareInstalledHost(t *testing.T, host, name string) {
	t.Helper()
	declareInstalledHosts(t, map[string]string{name: host})
}

// declareInstalledHosts makes the installed integrations declare each name's
// host, and only those, until the test ends or it is called again.
func declareInstalledHosts(t *testing.T, hosts map[string]string) {
	t.Helper()
	beforeHost, beforeDeclarations := integrationDeclaredHost, integrationDeclarations
	integrationDeclaredHost = func(_ context.Context, asked string) (declaredHost, bool) {
		if host, ok := hosts[asked]; ok {
			return declaredHost{Integration: "oa-" + asked + "-integration", Program: host, Key: declaredHostTestKey}, true
		}
		return declaredHost{}, false
	}
	integrationDeclarations = func(asked string) ([]integrationDeclaration, []string) {
		if hosts == nil {
			return nil, []string{"*"}
		}
		if host, ok := hosts[asked]; ok {
			return []integrationDeclaration{{Integration: "oa-" + asked + "-integration", Program: host, Signer: "declared"}}, nil
		}
		return nil, nil
	}
	t.Cleanup(func() { integrationDeclaredHost, integrationDeclarations = beforeHost, beforeDeclarations })
}

// runAsImage makes the bound caller's process image the file key.
func runAsImage(t *testing.T, key string) {
	t.Helper()
	before := callerImageKey
	callerImageKey = func(context.Context) (string, bool) { return key, key != "" }
	t.Cleanup(func() { callerImageKey = before })
}

// Installing an integration is the person's consent: the Panel's
// registration of the app its integration declares, for the declared and
// signed host program, holds the name with no question, whether it is a new
// install or the registration a preview's installer left waiting. A program
// of the same account that registers itself under that name gets what it
// gets today: one question, and no rule. A name the person blocked, or one
// another app holds, stays refused.
func TestInstalledIntegrationConnectsItsDeclaredHostWithNoQuestion(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	declareInstalledHost(t, f.lemonade.Program, "drafts")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: f.panel.Account, Program: identity.NormalizeSubjectProgram(exe)}
	if err := policy.Set(panel, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}

	r := d.register(ctx, panel, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"})
	if r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the installed integration's host was not registered: %+v", r)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "drafts"); len(q) != 0 {
		t.Fatalf("the installed integration's host was asked %d questions", len(q))
	}
	got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts")
	if got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || !got.Record.Rule.Permit || got.Record.Why != installedIntegrationHostWhy {
		t.Fatalf("the name was not written as the installed integration's: %+v", got)
	}

	// A program of the same account registering itself under the declared
	// name: asked once as today, and no rule of its own.
	agent := rwire.Subject{Account: f.panel.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent.exe"))}
	declareInstalledHost(t, f.lemonade.Program, "sketches")
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), agent, nil, "sketches", identity.Code{}, identity.ProofUnsigned); refusal != receiveNamePending {
		t.Fatalf("a program the integration does not declare got the name: %q", refusal)
	}
	if q := receiveQuestions(run, agent.Program, "sketches"); len(q) != 1 {
		t.Fatalf("the undeclared program was asked %d questions", len(q))
	}
	if got := policy.ReadRule(agent, grants.ApplicationReceiveAction, "app:sketches"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the undeclared program gained a rule: %+v", got)
	}

	// A question asked before the name was decided, as preview .4's installer
	// left one, is withdrawn once a rule decides the name.
	if err := policy.Set(agent, grants.ApplicationReceiveAction, "app:sketches", true); err != nil {
		t.Fatal(err)
	}
	f.a.withdrawSettledPermissions(ctx)
	if q := receiveQuestions(run, agent.Program, "sketches"); len(q) != 0 {
		t.Fatalf("a decided name still has %d open questions", len(q))
	}

	// The person's No stays: the declaration answers nothing over a Block.
	declareInstalledHost(t, f.lemonade.Program, "letters")
	if err := policy.Set(f.lemonade, grants.ApplicationReceiveAction, "app:letters", false); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "letters", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("an installed integration turned the person's No around: %q", refusal)
	}

	// Another app's name stays its own.
	declareInstalledHost(t, f.lemonade.Program, "notes")
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("an installed integration took another app's name: %q", refusal)
	}
}

// A program registering itself as the declared host must run the declared
// file. One that stood at the declared place while it started, then put the
// genuine file back, runs another image: it is asked once and gains no
// rule. The genuine host, running the held file, holds the name with no
// question.
func TestDeclaredHostMustBeTheCallersImage(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	declareInstalledHost(t, f.lemonade.Program, "drafts")
	drafts := wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}

	runAsImage(t, "another-file")
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("a caller running another image got the declared host's name: %+v", r)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "drafts"); len(q) != 1 {
		t.Fatalf("the caller running another image was asked %d questions", len(q))
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the caller running another image gained a rule: %+v", got)
	}

	runAsImage(t, "")
	declareInstalledHost(t, f.lemonade.Program, "letters")
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), f.lemonade, nil, "letters", identity.Code{}, identity.ProofUnsigned); refusal != receiveNamePending {
		t.Fatalf("a caller whose image is unknown got the declared host's name: %q", refusal)
	}

	runAsImage(t, declaredHostTestKey)
	declareInstalledHost(t, f.lemonade.Program, "notes")
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.lemonade.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.lemonade, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the declared host running its own file was refused: %+v", r)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "notes"); len(q) != 0 {
		t.Fatalf("the declared host running its own file was asked %d questions", len(q))
	}
}

// The installed integration answers its host's name question at most once,
// and only when the person never answered it. After a Not now the ordinary
// question path alone decides: within the interval the name is refused,
// after it the person is asked again, and the host registering again while
// that question is open, or after it expired, gains nothing silently.
func TestNotNowStaysForTheDeclaredHost(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	drafts := wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}
	if r := d.register(ctx, f.lemonade, drafts); r.Reason != receiveNamePending {
		t.Fatalf("the undeclared host was not asked: %+v", r)
	}
	asked := receiveQuestions(run, f.lemonade.Program, "drafts")
	if len(asked) != 1 {
		t.Fatalf("the host was asked %d questions", len(asked))
	}
	answer(t, f, asked[0], "refuse")
	noRule := func(when string) {
		t.Helper()
		if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome == rwire.RuleReadOutcomeFound {
			t.Fatalf("the declared host gained a rule %s: %+v", when, got)
		}
	}

	declareInstalledHost(t, f.lemonade.Program, "drafts")
	runAsImage(t, declaredHostTestKey)
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "name" {
		t.Fatalf("the declared host overruled the person's Not now: %+v", r)
	}
	noRule("after Not now")

	previous := firstUseRefuseInterval
	firstUseRefuseInterval = 0
	t.Cleanup(func() { firstUseRefuseInterval = previous })
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("after the Not now's interval the declared host was not asked again: %+v", r)
	}
	again := receiveQuestions(run, f.lemonade.Program, "drafts")
	if len(again) != 1 || again[0] == asked[0] {
		t.Fatalf("after the Not now's interval the host was not asked a new question: %v", again)
	}
	noRule("after the Not now's interval")

	// While the question asked again is open, the host registering again
	// gains nothing silently: the person's answer decides.
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("the declared host overruled the open question asked after a Not now: %+v", r)
	}
	noRule("while the question asked after a Not now was open")

	// The question asked again goes unanswered and ends; the next
	// registration is asked again.
	if _, err := f.a.book.WithdrawPendingPermissions(f.a.rights.owner, func(asks.PermissionRequest) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("after the question asked again ended the declared host was not asked: %+v", r)
	}
	noRule("after the question asked again ended")
}

// A name the installed integration gave, which the person then removed in
// the Panel, is not given again silently: the next registration asks.
func TestPersonsRemovalOfTheInstalledNameIsNotUndone(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	declareInstalledHost(t, f.lemonade.Program, "drafts")
	runAsImage(t, declaredHostTestKey)
	drafts := wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}
	if r := d.register(ctx, f.lemonade, drafts); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the declared host was not connected: %+v", r)
	}
	if err := policy.Revoke(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), f.lemonade, nil, "drafts", identity.Code{}, identity.ProofUnsigned); refusal != receiveNamePending {
		t.Fatalf("the name the person removed was given again: %q", refusal)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "drafts"); len(q) != 1 {
		t.Fatalf("after the person's removal the host was asked %d questions", len(q))
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the name the person removed came back: %+v", got)
	}
}

// A receiver name an installed integration's declaration granted follows the
// declaration. When the declared host moves to another place, the moved
// program registers with no question and the earlier one loses the name;
// when no installed integration declares it any more, the name is freed at
// the runtime's start; installing the integration again connects it again.
// A rule the person made is never touched.
func TestNameFollowsTheIntegrationDeclaration(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	runAsImage(t, declaredHostTestKey)
	declareInstalledHosts(t, map[string]string{"drafts": f.lemonade.Program, "notes": f.lemonade.Program})
	for _, name := range []string{"drafts", "notes"} {
		if r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: name, Program: f.lemonade.Program, Title: name, StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("the declared host was not connected to %s: %+v", name, r)
		}
	}
	// The person's own rule for another name of the same program.
	if err := policy.Set(f.lemonade, grants.ApplicationReceiveAction, "app:letters", true); err != nil {
		t.Fatal(err)
	}
	holds := func(s rwire.Subject, name string) bool {
		got := policy.ReadRule(s, grants.ApplicationReceiveAction, "app:"+name)
		return got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil && got.Record.Rule.Permit
	}

	// Moved: the integration now declares the host at another place.
	declareInstalledHosts(t, map[string]string{"drafts": f.comfy.Program, "notes": f.lemonade.Program})
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), f.comfy, nil, "drafts", identity.Code{}, identity.ProofUnsigned); refusal != "" {
		t.Fatalf("the moved host was refused its name: %q", refusal)
	}
	if q := receiveQuestions(run, f.comfy.Program, "drafts"); len(q) != 0 {
		t.Fatalf("the moved host was asked %d questions", len(q))
	}
	if holds(f.lemonade, "drafts") || !holds(f.comfy, "drafts") {
		t.Fatal("the name did not follow the declaration to the moved host")
	}

	// Unreadable, as while an installer replaces the integration: the
	// names stay as they were.
	declareInstalledHosts(t, nil)
	f.a.rights.followIntegrationDeclarations(ctx, "")
	if !holds(f.lemonade, "notes") || !holds(f.comfy, "drafts") {
		t.Fatal("an unreadable integration freed its names")
	}

	// Uninstalled: no integration declares notes; the runtime's start frees it.
	declareInstalledHosts(t, map[string]string{"drafts": f.comfy.Program})
	f.a.rights.followIntegrationDeclarations(ctx, "")
	if holds(f.lemonade, "notes") {
		t.Fatal("a name whose integration is gone stayed held")
	}
	if !holds(f.comfy, "drafts") || !holds(f.lemonade, "letters") {
		t.Fatal("the start pass touched a declared name or the person's own rule")
	}

	// Reinstalled: the declaration is back and connects with no question.
	declareInstalledHosts(t, map[string]string{"drafts": f.comfy.Program, "notes": f.lemonade.Program})
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), f.lemonade, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != "" {
		t.Fatalf("the reinstalled integration's host was refused: %q", refusal)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "notes"); len(q) != 0 {
		t.Fatalf("the reinstalled integration's host was asked %d questions", len(q))
	}

	// The person's own rule stays when no integration declares its name.
	f.a.rights.followIntegrationDeclarations(ctx, "")
	if !holds(f.lemonade, "letters") {
		t.Fatal("the pass removed the person's own rule")
	}
}
