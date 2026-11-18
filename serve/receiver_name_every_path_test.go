package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func receiverPathRun(t *testing.T) (*selfRegisteredRun, *rights.DecisionPolicy) {
	run := newSelfRegisteredRunWith(t, true)
	run.d.receiveGrant = run.f.a.rights.receiveGrant
	run.f.a.rights.firstUse = run.f.a.admitFirstUse
	run.f.a.rights.firstUseAnswered = run.f.a.firstUseAnswered
	run.f.a.rights.installedHostOnce = run.d
	policy := run.f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	return run, policy
}

// A caller whose standing permits every action, as an elevated one's does,
// still meets the name check: a held name is refused and a new one waits
// for the person.
func TestElevatedCallerMeetsTheReceiverNameCheck(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	standing := rights.AccountDefault{Name: "test-standing", EveryAction: true, EveryResource: true, AllPrograms: true,
		Covers: func(_ context.Context, s rwire.Subject, _ string) bool {
			return identity.SameSubjectProgram(s.Program, f.lemonade.Program)
		}}
	if err := policy.ConfigureDefaults(f.lemonade.Account, []rights.AccountDefault{standing}, nil); err != nil {
		t.Skip("the fixture's policy is frozen:", err)
	}
	if got := f.a.rights.decide(ctx, f.lemonade, grants.ApplicationReceiveAction, "app:notes"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the standing does not permit the name: %v", got.Outcome)
	}
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("standing took a held name: %q", refusal)
	}
	if r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}); r.Reason != receiveNamePending {
		t.Fatalf("standing registered a new name without the person: %+v", r)
	}
}

// The operator registering another program's entry meets the same check for
// that program. A held name is refused on every path, and a free name waits
// for the person whoever registers it, the Panel included: the Panel's
// program can be started by any script.
func TestOperatorRegistrationMeetsTheReceiverNameCheck(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	exe := testProgram(t)
	panelImage, err := openPanelImage(ctx, fileid.Self, exe, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = panelImage.Close() })
	f.a.rights.panels = panelRoster{images: []fileid.Handle{panelImage}, imagePaths: []string{exe}}
	panel := rwire.Subject{Account: f.panel.Account, Program: identity.NormalizeSubjectProgram(exe)}
	agent := rwire.Subject{Account: f.panel.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent.exe"))}
	for _, s := range []rwire.Subject{panel, agent} {
		if err := policy.Set(s, ActionApplicationManage, "account", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	for _, by := range []rwire.Subject{panel, agent, f.panel} {
		r := d.register(ctx, by, wire.ApplicationDescriptor{Name: "notes", Program: f.lemonade.Program, Title: "Notes", StartGuidance: "Open"})
		if r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "name" {
			t.Fatalf("an operator registered another program under a held name: %+v", r)
		}
	}
	for i, by := range []rwire.Subject{panel, agent, f.panel} {
		name := []string{"drafts", "sketches", "letters"}[i]
		r := d.register(ctx, by, wire.ApplicationDescriptor{Name: name, Program: f.lemonade.Program, Title: "Notes", StartGuidance: "Open"})
		if r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
			t.Fatalf("%s granted a free name without the person: %+v", by.Program, r)
		}
		if q := receiveQuestions(run, f.lemonade.Program, name); len(q) != 1 {
			t.Fatalf("%s's registration asked %d questions", by.Program, len(q))
		}
		if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:"+name); got.Outcome == rwire.RuleReadOutcomeFound {
			t.Fatalf("%s's registration wrote the name before the answer", by.Program)
		}
	}
}

// A signed app whose Connect wrote its name for its publisher registers
// again under that name: the holder is its pinned publisher, not its path.
func TestConnectWrittenNameKeepsItsSignedHolder(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	code := identity.Code{Trusted: true, Subject: "CN=Vendor, O=Vendor, C=US", Organization: "Vendor", CommonName: "Vendor", Country: "US", Product: "Vendor App", OriginalName: "vendor-app.exe"}
	pinned, _ := policy.ConnectSubject(f.lemonade.Account, identity.FactsOfHeldFile(nil, f.lemonade.Program, code, identity.ProofBound))
	if pinned.Program == f.lemonade.Program {
		t.Fatalf("the fixture's signature proves no publisher for %q", f.lemonade.Program)
	}
	if err := policy.Set(pinned, grants.ApplicationReceiveAction, "app:vendor-app", true); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "vendor-app", code, identity.ProofBound); refusal != "" {
		t.Fatalf("the app's own pinned name was refused: %q", refusal)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.comfy, nil, "vendor-app", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("another program took the publisher's name: %q", refusal)
	}
}

// A signed app's registration that waited for the runtime's save of the
// person's Allow takes its name at the first try: the save wrote the permit
// for the publisher its image proves.
func TestSignedRegistrationThatJoinedTheSaveTakesItsName(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	code := identity.Code{Trusted: true, Subject: "CN=Vendor, O=Vendor, C=US", Organization: "Vendor", CommonName: "Vendor", Country: "US", Product: "Vendor App", OriginalName: "vendor-app.exe"}
	pinned, _ := policy.ConnectSubject(f.lemonade.Account, identity.FactsOfHeldFile(nil, f.lemonade.Program, code, identity.ProofBound))
	if pinned.Program == f.lemonade.Program {
		t.Fatalf("the fixture's signature proves no publisher for %q", f.lemonade.Program)
	}
	saved := f.a.rights.firstUse
	t.Cleanup(func() { f.a.rights.firstUse = saved })
	// The answered question opens no new one; the request waits for the
	// save, which writes the publisher's permit.
	f.a.rights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		if err := policy.Set(pinned, grants.ApplicationReceiveAction, "app:vendor-app", true); err != nil {
			t.Error(err)
		}
		return ""
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "vendor-app", code, identity.ProofBound); refusal != "" {
		t.Fatalf("the signed app's saved name was refused: %q", refusal)
	}
}

// On a machine whose desktop shell is elevated, no Presenter can ask the
// person, and the elevated-callers default
// decides an elevated app's own name with no question: the permit is
// written for the person's Rights page. A held name is still refused, and an
// app the default does not cover still waits for the person.
func TestElevatedCallerGetsItsOwnNameWithoutAQuestion(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	elevated := rights.AccountDefault{Name: "test-elevated", EveryAction: true, EveryResource: true, AllPrograms: true,
		Covers: func(ctx context.Context, s rwire.Subject, _ string) bool {
			if !identity.SameSubjectProgram(s.Program, f.lemonade.Program) {
				return false
			}
			noteElevated(ctx)
			return true
		}}
	if err := policy.ConfigureDefaults(f.lemonade.Account, append(f.a.rights.accountDefaults(), elevated), nil); err != nil {
		t.Skip("the fixture's policy is frozen:", err)
	}
	f.a.rights.shellElevated = func() bool { return true }
	if r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the elevated app's own name was refused: %+v", r)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "drafts"); len(q) != 0 {
		t.Fatalf("the elevated app was asked: %v", q)
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || got.Record.Why != receiveElevatedWhy {
		t.Fatalf("the elevated grant was not written for Rights: %+v", got)
	}
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, f.lemonade, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("the elevated app took a held name: %q", refusal)
	}
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "letters", Program: f.comfy.Program, Title: "Letters", StartGuidance: "Open"}); r.Reason != receiveNamePending {
		t.Fatalf("an app the default does not cover got a name without the person: %+v", r)
	}
}

// On a machine whose desktop shell is unelevated, a Presenter can ask the
// person: an elevated caller's own new name waits for the answer like any
// other app's, with one question.
func TestElevatedCallerOnAnUnelevatedShellIsAsked(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	elevated := rights.AccountDefault{Name: "test-elevated", EveryAction: true, EveryResource: true, AllPrograms: true,
		Covers: func(ctx context.Context, s rwire.Subject, _ string) bool {
			if !identity.SameSubjectProgram(s.Program, f.lemonade.Program) {
				return false
			}
			noteElevated(ctx)
			return true
		}}
	if err := policy.ConfigureDefaults(f.lemonade.Account, append(f.a.rights.accountDefaults(), elevated), nil); err != nil {
		t.Skip("the fixture's policy is frozen:", err)
	}
	f.a.rights.shellElevated = func() bool { return false }
	r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"})
	if r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("an elevated caller got a name silently on an unelevated shell: %+v", r)
	}
	if q := receiveQuestions(run, f.lemonade.Program, "drafts"); len(q) != 1 {
		t.Fatalf("the elevated caller was asked %d questions", len(q))
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the name was written before the person answered")
	}
}

// receiverHoldRun is receiverPathRun with the runtime's question, answer
// wait and held-registration wiring.
func receiverHoldRun(t *testing.T) (*selfRegisteredRun, *rights.DecisionPolicy) {
	run, policy := receiverPathRun(t)
	run.f.a.rights.awaitQuestions = run.f.a.awaitQuestions
	run.d.receiveAwait = run.f.a.rights.awaitReceiveName
	run.d.receiveGrantAsked = run.f.a.rights.receiveGrantAsked
	run.d.pendingLife = run.ctx
	return run, policy
}

// An operator registering another program, as a CLI does on behalf of its
// desktop app, is held while the name waits and applied after the person's
// Allow. A Deny, an image swapped since the refusal and an entry registered
// since the refusal each leave the held request unapplied.
func TestOperatorRegistrationForAnotherProgramCompletesOnAllow(t *testing.T) {
	for _, option := range []string{"allow", "refuse", "swapped", "newer"} {
		t.Run(option, func(t *testing.T) {
			run, policy := receiverHoldRun(t)
			ctx, d, f := run.ctx, run.d, run.f
			image := strings.Repeat("a", 64)
			d.legacyPin = func(_ context.Context, program string) (applicationLegacyPin, error) {
				return applicationLegacyPin{Program: program, Proof: identity.ProofUnsigned, Image: image, ImageSize: 1}, nil
			}
			cli := rwire.Subject{Account: f.panel.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "cli.exe"))}
			if err := policy.Set(cli, ActionApplicationManage, "account", true); err != nil {
				t.Fatal(err)
			}
			v := wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}
			if r := d.register(ctx, cli, v); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
				t.Fatalf("the first registration was not held for the name: %+v", r)
			}
			held := d.pending.get(f.lemonade.Program, "drafts")
			if held == nil || held.via != "operator" || !oasetup.SamePrograms(held.subject.Program, cli.Program) {
				t.Fatalf("the registration was not held as the operator's: %+v", held)
			}
			q := receiveQuestions(run, f.lemonade.Program, "drafts")
			if len(q) != 1 {
				t.Fatalf("the registration asked %d questions", len(q))
			}
			switch option {
			case "swapped":
				image = strings.Repeat("b", 64)
			case "newer":
				newer := v
				newer.Title = "Newer drafts"
				d.mu.Lock()
				d.descriptors["drafts"] = newer
				d.mu.Unlock()
			}
			answer(t, f, q[0], map[string]string{"refuse": "refuse"}[option]+map[bool]string{true: "allow"}[option != "refuse"])
			if option != "refuse" {
				snapshot, err := policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				if out, err := f.a.applyOperatorAllow(ctx, f.a.rights.self(), snapshot.Revision, q[0], func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatal(out, err)
				}
			}
			select {
			case <-held.done:
			case <-t.Context().Done():
				t.Fatal("the held registration was not settled")
			}
			d.mu.Lock()
			got, ok := d.descriptors["drafts"]
			d.mu.Unlock()
			switch option {
			case "allow":
				if !ok || !oasetup.SamePrograms(got.Program, f.lemonade.Program) || got.Title != "Drafts" {
					t.Fatalf("the allowed registration reads %+v %v", got, ok)
				}
			case "newer":
				if got.Title != "Newer drafts" {
					t.Fatalf("the held apply replaced a newer entry: %+v", got)
				}
			default:
				if ok {
					t.Fatalf("after %s the entry reads %+v", option, got)
				}
			}
		})
	}
}

// One caller holds at most maxHeldPerCaller requests; a request for a name
// it already holds replaces that one.
func TestHeldRegistrationsAreBoundedPerCaller(t *testing.T) {
	var s pendingNames
	caller := rwire.Subject{Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "cli.exe"))}
	hold := func(name string) context.Context {
		return s.put(t.Context(), &pendingNameRegistration{subject: caller, name: name, source: applicationV3Source{Program: caller.Program + "-target"}})
	}
	for i := range maxHeldPerCaller {
		if hold(fmt.Sprint("app", i)) == nil {
			t.Fatalf("request %d was refused under the bound", i)
		}
	}
	if hold("one-more") != nil {
		t.Fatal("a caller held more than the bound")
	}
	if hold("app0") == nil {
		t.Fatal("a newer request for a held name was refused")
	}
}
