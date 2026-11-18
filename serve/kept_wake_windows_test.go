//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// keptWakeFlow is the example wake flow with the sender's 0.9.0 start permit
// on the earlier form.
type keptWakeFlow struct {
	*exampleWakeFlow
	sender           rwire.Subject
	current, earlier string
	asked            int
	wakes            int
}

func newKeptWakeFlow(t *testing.T) *keptWakeFlow {
	t.Helper()
	app, panel := exampleHostUnlimitedDocuments(t)
	f := &keptWakeFlow{exampleWakeFlow: newExampleWakeFlowOf(t, "", app, panel)}
	f.run.d.panelProof = func(context.Context, string) error { return nil }
	f.policy.kept()
	f.sender = rwire.Subject{Account: f.actor.Account, Program: f.actor.Program}
	f.current = messageStartResource(exampleIntegrationApp)
	f.earlier = messageStartResourceWorded("receiver-090", "earlier")
	if err := f.policy.policy.Set(f.sender, grants.ApplicationMessageStartAction, f.earlier, true); err != nil {
		t.Fatal(err)
	}
	f.h.messageRights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		f.asked++
		return "pending"
	}
	return f
}

// carry carries the earlier permit to the current resource, labelled for
// the kept wake when kept.
func (f *keptWakeFlow) carry(t *testing.T, kept bool) {
	t.Helper()
	c := rights.RuleCarry{Subject: f.sender, Action: grants.ApplicationMessageStartAction, To: f.current, Blocks: []string{f.earlier}, Permits: []string{f.earlier}}
	if kept {
		c.Label = keptWakeLabelFor(f.program)
	}
	if _, err := f.policy.policy.CarryRules(f.run.ctx, []rights.RuleCarry{c}, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

// woke sends one message and reports whether it woke the closed chat with
// the host's tools unlimited.
func (f *keptWakeFlow) woke(t *testing.T) bool {
	t.Helper()
	f.later.Add(int64(time.Hour))
	key, rec, _ := f.send(f.wakes)
	f.wakes++
	before := len(f.helper.calls())
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, rec); err != nil {
		t.Fatal(err)
	}
	calls := f.helper.calls()
	return len(calls) == before+1 && !calls[len(calls)-1].LimitHostTools
}

func (f *keptWakeFlow) receiver() rwire.Subject {
	return rwire.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}
}

// A start rule that another writer gave the runtime's setter and the
// carry's reason, or that a subject move or an installation move wrote,
// keeps no wake with the host's tools unlimited.
func TestKeptWakeIgnoresOtherWriters(t *testing.T) {
	for _, writer := range []string{"request", "subject move", "install move"} {
		t.Run(writer, func(t *testing.T) {
			f := newKeptWakeFlow(t)
			p := f.policy.policy
			other := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "other.exe")}
			switch writer {
			case "request":
				read := p.ReadRule(f.sender, grants.ApplicationMessageStartAction, f.current)
				allow := true
				if edit, err := p.ChangeRule(read.Revision, f.sender, grants.ApplicationMessageStartAction, f.current,
					rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy, Permit: &allow}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("request: %+v %v", edit, err)
				}
			case "subject move":
				if err := p.Set(other, grants.ApplicationMessageStartAction, f.current, true); err != nil {
					t.Fatal(err)
				}
				if _, err := p.MoveSubjectRules(f.run.ctx, other, f.sender, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "install move":
				if err := p.Set(other, grants.ApplicationMessageStartAction, f.current, true); err != nil {
					t.Fatal(err)
				}
				source := rwire.PolicyRule{Subject: other, Action: grants.ApplicationMessageStartAction, Resource: f.current, Permit: true}
				rule := rwire.PolicyRule{Subject: f.sender, Action: grants.ApplicationMessageStartAction, Resource: f.current, Permit: true}
				if _, _, err := p.EnsureRulesFromMove(f.run.ctx, []rwire.PolicyRule{source}, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if f.woke(t) {
				t.Fatalf("%s: a rule no carry labelled woke the chat with the host unlimited", writer)
			}
			// Positive step: after a person's Revoke the labelled carry in
			// this flow wakes the chat with the host unlimited.
			if err := p.Revoke(f.sender, grants.ApplicationMessageStartAction, f.current); err != nil {
				t.Fatal(err)
			}
			f.carry(t, true)
			if !f.woke(t) {
				t.Fatalf("%s: the labelled carry did not wake", writer)
			}
		})
	}
}

// A Panel Allow and a command-line grant that leave the permit as it was,
// and a full-tools Never, each end the kept wake and delete its entry.
func TestPersonAnswerEndsKeptWake(t *testing.T) {
	for _, answer := range []string{"panel allow", "command line", "full tools never"} {
		t.Run(answer, func(t *testing.T) {
			f := newKeptWakeFlow(t)
			f.carry(t, true)
			if !f.woke(t) || f.asked != 0 {
				t.Fatalf("the carried permit: asked %d", f.asked)
			}
			p := f.policy.policy
			switch answer {
			case "panel allow":
				// The person answers after the carry, so the Allow is a
				// rule of its own time even where the runtime and the
				// Panel are one program.
				p.Clock = func() time.Time { return time.Now().Add(keptRuleLater) }
				read := p.ReadRule(f.sender, grants.ApplicationMessageStartAction, f.current)
				allow := true
				by := rwire.Subject{Account: f.sender.Account, Program: f.run.f.panel.Program}
				if edit, err := p.ChangeRule(read.Revision, f.sender, grants.ApplicationMessageStartAction, f.current,
					rights.RuleEdit{By: by, Permit: &allow}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("allow: %+v %v", edit, err)
				}
			case "command line":
				if err := p.Set(f.sender, grants.ApplicationMessageStartAction, f.current, true); err != nil {
					t.Fatal(err)
				}
			case "full tools never":
				if err := p.Set(f.receiver(), grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, false); err != nil {
					t.Fatal(err)
				}
			}
			// The wake decision is the proof: a helper call that fails on
			// its own would hide a wake decided with the host unlimited.
			f.run.d.integrationWakes.record(f.helper.app, f.actor.Application, integrationWakeState{})
			if f.woke(t) {
				t.Fatalf("%s did not end the kept wake", answer)
			}
			if last, _ := f.run.d.integrationWakes.last(f.helper.app, f.actor.Application); last.on && !last.limitHostTools {
				t.Fatalf("%s: the wake was decided with the host's tools unlimited", answer)
			}
			if entries := keptWakeEntries(t, f.policy); len(entries) != 0 {
				t.Fatalf("%s left entries %+v", answer, entries)
			}
		})
	}
}

// keptRuleTTL is the expiry the test gives a carried permit, and
// keptRuleLater a policy clock moved past the carry: both are data.
const (
	keptRuleTTL   = time.Hour
	keptRuleLater = time.Minute
	// keptRuleExpired is a clock past the permit's expiry.
	keptRuleExpired = 2 * keptRuleTTL
)

// A Never given on the 0.9.0 form after the carry replaces the carried
// permit at the next carry: the start is refused and nothing wakes.
func TestNeverUnderEarlierReleaseWins(t *testing.T) {
	f := newKeptWakeFlow(t)
	f.carry(t, true)
	if !f.woke(t) {
		t.Fatal("the carried permit did not wake")
	}
	f.policy.policy.Clock = func() time.Time { return time.Now().Add(keptRuleLater) }
	if err := f.policy.policy.Set(f.sender, grants.ApplicationMessageStartAction, f.earlier, false); err != nil {
		t.Fatal(err)
	}
	f.carry(t, true)
	if read := f.policy.policy.ReadRule(f.sender, grants.ApplicationMessageStartAction, f.current); read.Record == nil || read.Record.Rule.Permit {
		t.Fatalf("the later Never did not carry: %+v", read.Record)
	}
	before := len(f.helper.calls())
	f.woke(t)
	if len(f.helper.calls()) != before {
		t.Fatal("a refused start woke the chat")
	}
	// Positive step: the person's Allow with full tools wakes the same chat.
	if err := f.policy.policy.Set(f.sender, grants.ApplicationMessageStartAction, f.current, true); err != nil {
		t.Fatal(err)
	}
	if err := f.policy.policy.Set(f.receiver(), grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true); err != nil {
		t.Fatal(err)
	}
	if !f.woke(t) {
		t.Fatal("a permitted start did not wake the chat")
	}
}

// The kept wake needs the live, unchanged rule and a readable record: an
// expired rule, a changed digest, a damaged or missing record give a
// limited host, and a proven declaration that the integration limits the
// host's tools deletes its entries.
func TestKeptWakeNeedsLiveExactRule(t *testing.T) {
	for _, change := range []string{"expired", "source changed", "digest", "damaged", "missing", "declaration"} {
		t.Run(change, func(t *testing.T) {
			f := newKeptWakeFlow(t)
			f.carry(t, true)
			if change != "declaration" && !f.woke(t) {
				t.Fatal("the carried rule did not wake before the change")
			}
			path := f.policy.kept().path
			switch change {
			case "expired", "source changed":
				p := f.policy.policy
				if change == "expired" {
					if err := p.Revoke(f.sender, grants.ApplicationMessageStartAction, f.current); err != nil {
						t.Fatal(err)
					}
				}
				read := p.ReadRule(f.sender, grants.ApplicationMessageStartAction, f.earlier)
				allow := true
				if edit, err := p.ChangeRule(read.Revision, f.sender, grants.ApplicationMessageStartAction, f.earlier,
					rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy, Permit: &allow, TTL: keptRuleTTL}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("expiry: %+v %v", edit, err)
				}
				if change == "expired" {
					f.carry(t, true)
					p.Clock = func() time.Time { return time.Now().Add(keptRuleExpired) }
				}
			case "digest":
				if err := f.policy.kept().change(func(rec *keptWakeRecord) bool {
					for i := range rec.Entries {
						rec.Entries[i].Rule = []string{"0"}
					}
					return true
				}); err != nil {
					t.Fatal(err)
				}
			case "damaged":
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "declaration":
				_, rec, _ := f.send(f.wakes)
				target, err := f.h.directory.prepareMessageStart(f.run.ctx, exampleIntegrationApp)
				if err != nil || target.Integration == nil {
					t.Fatalf("target %+v %v", target, err)
				}
				// The kept panel manifest is shared; the change goes on copies.
				declared := *target.Integration
				panel := *declared.panel
				wake := *panel.Wake
				wake.LimitsHostTools = true
				panel.Wake = &wake
				declared.panel = &panel
				declared.proven = true
				target.Integration = &declared
				if f.h.chatSettingsWake(f.run.ctx, rec, target) {
					t.Fatal("a declaration that limits the host kept the wake")
				}
				if entries := keptWakeEntries(t, f.policy); len(entries) != 0 {
					t.Fatalf("the entries stayed: %+v", entries)
				}
				return
			}
			if f.woke(t) {
				t.Fatalf("%s: the host was unlimited", change)
			}
		})
	}
}

// The kept-wake entry follows its rule through a takeover's move, an
// installation move's copy, and a stop between the record's write and the
// rights file's replacement; a moved rule's later person edit still ends it.
func TestKeptWakeSurvivesHelperMoves(t *testing.T) {
	for _, order := range []string{"carry then move", "carry inside move", "carry then install copy", "stop before replace"} {
		t.Run(order, func(t *testing.T) {
			f := newKeptWakeFlow(t)
			p, k := f.policy.policy, f.policy.kept()
			moved := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "Program Files", "helper.exe")}
			edit := rights.RuleEdit{By: f.policy.self(), Why: installedByAdministratorWhy}
			label := rights.RuleCarry{Subject: f.sender, Action: grants.ApplicationMessageStartAction, To: f.current, Permits: []string{f.earlier}, Label: keptWakeLabelFor(f.program)}
			want := moved
			switch order {
			case "carry then move":
				f.carry(t, true)
				if _, err := p.MoveSubjectRules(f.run.ctx, f.sender, moved, edit, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "carry inside move":
				if _, err := p.MoveSubjectRulesCarrying(f.run.ctx, f.sender, moved, []rights.RuleCarry{label}, edit, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "carry then install copy":
				f.carry(t, true)
				var sources, rules []rwire.PolicyRule
				for _, resource := range []string{f.earlier, f.current} {
					sources = append(sources, rwire.PolicyRule{Subject: f.sender, Action: grants.ApplicationMessageStartAction, Resource: resource, Permit: true})
					rules = append(rules, rwire.PolicyRule{Subject: moved, Action: grants.ApplicationMessageStartAction, Resource: resource, Permit: true})
				}
				if _, _, err := p.EnsureRulesFromMove(f.run.ctx, sources, rules, edit, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "stop before replace":
				f.carry(t, true)
				stop := errors.New("stopped")
				p.ObserveRuleWrites(func(ctx context.Context, w []rights.RuleWrite) error {
					if err := k.observe(ctx, w); err != nil {
						return err
					}
					return stop
				})
				if _, err := p.MoveSubjectRules(f.run.ctx, f.sender, moved, edit, func() error { return nil }); !errors.Is(err, stop) {
					t.Fatalf("stop: %v", err)
				}
				p.ObserveRuleWrites(k.observe)
				want = f.sender
			}
			if !k.holds(f.run.ctx, p, want, grants.ApplicationMessageStartAction, f.current, f.program) {
				t.Fatalf("%s: the entry did not follow its rule: %+v", order, keptWakeEntries(t, f.policy))
			}
			if want == f.sender && !f.woke(t) {
				t.Fatalf("%s: the kept wake ended", order)
			}
			if err := p.Set(want, grants.ApplicationMessageStartAction, f.current, true); err != nil {
				t.Fatal(err)
			}
			if k.holds(f.run.ctx, p, want, grants.ApplicationMessageStartAction, f.current, f.program) {
				t.Fatalf("%s: a person's answer after the move kept the wake", order)
			}
		})
	}
}

// The 0.9.0 state of three helpers that each hold a start permit toward
// the closed chat: Claude's helper moves by a takeover, after the carry or
// inside it; OpenCode's helper moves with the installation, its rule copy
// started before the carry and held until the carry is done; the third
// helper stays where it was. Each moved rule keeps its entry, the helper
// that stayed still wakes the chat with the host unlimited, and nobody is
// asked.
func TestKeptWakeSurvivesHelperMovesFrom090(t *testing.T) {
	for _, order := range []string{"takeover after carry", "takeover carries"} {
		t.Run(order, func(t *testing.T) {
			f := newKeptWakeFlow(t)
			p, k := f.policy.policy, f.policy.kept()
			root := t.TempDir()
			before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
			for _, dir := range []string{before, after} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			claude := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "oa-claude-integration.exe")}
			claudeMoved := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "Program Files", "oa-claude-integration.exe")}
			opencode := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(before, "oa-opencode-integration.exe")}
			opencodeMoved := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(after, "oa-opencode-integration.exe")}
			if err := os.WriteFile(opencodeMoved.Program, []byte("0.9.1 helper"), 0o600); err != nil {
				t.Fatal(err)
			}
			earlier := map[string]string{}
			for _, s := range []rwire.Subject{claude, opencode} {
				earlier[s.Program] = messageStartResourceWorded("receiver-090", s.Program)
				if err := p.Set(s, grants.ApplicationMessageStartAction, earlier[s.Program], true); err != nil {
					t.Fatal(err)
				}
			}
			label := func(s rwire.Subject, from string) rights.RuleCarry {
				return rights.RuleCarry{Subject: s, Action: grants.ApplicationMessageStartAction, To: f.current, Blocks: []string{from}, Permits: []string{from}, Label: keptWakeLabelFor(f.program)}
			}
			edit := rights.RuleEdit{By: f.policy.self(), Why: installedByAdministratorWhy}

			// The installation's rule copy starts with the runtime and waits
			// for the carry, as composition starts it. The test runtime's
			// rights open without the start's gate, so it is made here as
			// the start makes it.
			f.policy.startupCarried = make(chan struct{})
			move := installMove{tools: after, folders: []string{before, after}, shipped: func(program string) bool {
				return program == opencodeMoved.Program
			}}
			copied := make(chan struct{})
			go func() {
				defer close(copied)
				if f.policy.awaitStartupCarry(f.run.ctx) {
					f.policy.repairMovedRules(f.run.ctx, move, func(err error) { t.Log(err) })
				}
			}()

			carries := []rights.RuleCarry{label(f.sender, f.earlier), label(opencode, earlier[opencode.Program])}
			if order == "takeover after carry" {
				carries = append(carries, label(claude, earlier[claude.Program]))
			}
			if _, err := p.CarryRules(f.run.ctx, carries, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			f.policy.finishStartupCarry()
			<-copied
			switch order {
			case "takeover after carry":
				if _, err := p.MoveSubjectRules(f.run.ctx, claude, claudeMoved, edit, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "takeover carries":
				if _, err := p.MoveSubjectRulesCarrying(f.run.ctx, claude, claudeMoved, []rights.RuleCarry{label(claude, earlier[claude.Program])}, edit, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			for _, s := range []rwire.Subject{claudeMoved, opencodeMoved, f.sender} {
				if !k.holds(f.run.ctx, p, s, grants.ApplicationMessageStartAction, f.current, f.program) {
					t.Fatalf("%s lost its kept wake: %+v", s.Program, keptWakeEntries(t, f.policy))
				}
			}
			if !f.woke(t) || f.asked != 0 {
				t.Fatalf("the helper that stayed: asked %d", f.asked)
			}
		})
	}
}

// A .4 permit on the receiver's integration form carries as a plain start
// rule that stays the person's answer, with no kept-wake entry: the chat wakes only as the full-tools rule
// says. A 0.9.0 codex-v1 recipe permit of a receiver that holds a kept
// integration declaration gets no entry either; the update from 0.9.0 with
// the placed Codex image checks that through discovery.
func TestFourthPreviewPermitGetsNoKeptWake(t *testing.T) {
	f := newKeptWakeFlow(t)
	d, ctx := f.run.d, f.run.ctx
	targets, err := d.earlierStartTargets(ctx, exampleIntegrationApp)
	if err != nil || len(targets) == 0 || targets[0].Integration == nil {
		t.Fatalf("earlier targets %+v %v", targets, err)
	}
	var image applicationAgentImage
	source := d.currentAgentEnrollmentImage(ctx, "sender", &image)
	earlier := earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, image), targets[0], messageStartWording())
	if err := f.policy.policy.Set(f.sender, grants.ApplicationMessageStartAction, earlier, true); err != nil {
		t.Fatal(err)
	}
	if err := d.translateStartPermits(ctx, f.policy, ""); err != nil {
		t.Fatal(err)
	}
	if got := f.policy.policy.ReadRule(f.sender, grants.ApplicationMessageStartAction, f.current); got.Record == nil || !got.Record.Rule.Permit || got.Record.Why != "" {
		t.Fatalf("the integration-form permit did not carry: %+v", got)
	}
	if entries := keptWakeEntries(t, f.policy); len(entries) != 0 {
		t.Fatalf("the integration-form permit got entries %+v", entries)
	}
	if f.woke(t) || f.asked != 0 {
		t.Fatalf("the chat woke with the host unlimited, or asked %d", f.asked)
	}
}

// A wake of another receiver whose proven declaration limits the host's
// tools leaves the kept entry; an unproven limiting declaration of the
// entry's own receiver leaves it too; a proven one of its own receiver
// deletes it.
func TestLimitingWakeDropsOnlyItsOwnEntries(t *testing.T) {
	f := newKeptWakeFlow(t)
	f.carry(t, true)
	_, rec, _ := f.send(f.wakes)
	target, err := f.h.directory.prepareMessageStart(f.run.ctx, exampleIntegrationApp)
	if err != nil || target.Integration == nil {
		t.Fatalf("target %+v %v", target, err)
	}
	limiting := func(app string, proven bool) applicationMessageStartRequest {
		declared := *target.Integration
		panel := *declared.panel
		wake := *panel.Wake
		wake.LimitsHostTools = true
		panel.Wake = &wake
		declared.panel = &panel
		declared.proven = proven
		other := target
		other.Application = app
		other.Integration = &declared
		return other
	}
	for _, step := range []struct {
		app    string
		proven bool
		kept   bool
	}{{"oa-claude-integration", true, true}, {exampleIntegrationApp, false, true}, {exampleIntegrationApp, true, false}} {
		f.h.chatSettingsWake(f.run.ctx, rec, limiting(step.app, step.proven))
		if got := len(keptWakeEntries(t, f.policy)) == 1; got != step.kept {
			t.Fatalf("%s proven %v: entry kept %v", step.app, step.proven, got)
		}
	}
}

// The kept wake belongs to the receiver program the carry saw and to a
// proven declaration: the same name on an unproven declaration, or on
// another program, keeps no wake and leaves the entry to its receiver.
func TestKeptWakeNeedsItsProvenReceiver(t *testing.T) {
	f := newKeptWakeFlow(t)
	f.carry(t, true)
	if !f.woke(t) {
		t.Fatal("the carried permit did not wake")
	}
	_, rec, _ := f.send(f.wakes)
	target, err := f.h.directory.prepareMessageStart(f.run.ctx, exampleIntegrationApp)
	if err != nil || target.Integration == nil {
		t.Fatalf("target %+v %v", target, err)
	}
	unproven := target
	declared := *target.Integration
	declared.proven = false
	unproven.Integration = &declared
	if f.h.chatSettingsWake(f.run.ctx, rec, unproven) {
		t.Fatal("an unproven declaration kept the wake")
	}
	if len(keptWakeEntries(t, f.policy)) != 1 {
		t.Fatal("an unproven declaration changed the record")
	}
	if !f.h.chatSettingsWake(f.run.ctx, rec, target) {
		t.Fatal("the carried receiver lost its wake")
	}
	other := target
	other.Descriptor.Program = filepath.Join(t.TempDir(), "other.exe")
	if f.h.chatSettingsWake(f.run.ctx, rec, other) {
		t.Fatal("another program under the receiver's name kept the wake")
	}
	if entries := keptWakeEntries(t, f.policy); len(entries) != 1 {
		t.Fatalf("another receiver's lookup changed the record: %+v", entries)
	}
	if !f.h.chatSettingsWake(f.run.ctx, rec, target) {
		t.Fatal("the carried receiver lost its wake to another receiver's lookup")
	}
}

// A receiver that holds no rule of its own and moves with the installation
// keeps its kept wake at the moved program.
func TestKeptWakeFollowsAReceiverWithoutRules(t *testing.T) {
	f := newKeptWakeFlow(t)
	p, k := f.policy.policy, f.policy.kept()
	root := t.TempDir()
	before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
	for _, dir := range []string{before, after} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	receiver := filepath.Join(before, "oa-codex-integration.exe")
	moved := filepath.Join(after, "oa-codex-integration.exe")
	if err := os.WriteFile(moved, []byte("0.9.1 helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := rights.RuleCarry{Subject: f.sender, Action: grants.ApplicationMessageStartAction, To: f.current, Blocks: []string{f.earlier}, Permits: []string{f.earlier}, Label: keptWakeLabelFor(receiver)}
	if _, err := p.CarryRules(f.run.ctx, []rights.RuleCarry{c}, rights.RuleEdit{By: f.policy.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	move := installMove{tools: after, folders: []string{before, after}, shipped: func(program string) bool { return program == moved }}
	f.policy.repairMovedRules(f.run.ctx, move, func(err error) { t.Error(err) })
	if !k.holds(f.run.ctx, p, f.sender, grants.ApplicationMessageStartAction, f.current, moved) {
		t.Fatalf("the moved receiver lost its kept wake: %+v", keptWakeEntries(t, f.policy))
	}
}

// endsOnce reports itself ended to its first check only, so the start
// rule's read fails and a later source read would succeed.
type endsOnce struct {
	context.Context
	ended atomic.Bool
}

func (c *endsOnce) Err() error {
	if !c.ended.Swap(true) {
		return context.Canceled
	}
	return c.Context.Err()
}

// A lookup whose caller has ended reads no rule: it keeps no wake for that
// call and leaves the entry, and the next wake keeps the chat's settings.
func TestKeptWakeSurvivesAnEndedLookup(t *testing.T) {
	f := newKeptWakeFlow(t)
	f.carry(t, true)
	ended := &endsOnce{Context: f.run.ctx}
	if f.policy.kept().holds(ended, f.policy.policy, f.sender, grants.ApplicationMessageStartAction, f.current, f.program) {
		t.Fatal("an ended lookup kept the wake")
	}
	if !ended.ended.Load() {
		t.Fatal("the start rule read did not see the ended lookup")
	}
	if entries := keptWakeEntries(t, f.policy); len(entries) != 1 {
		t.Fatalf("an ended lookup changed the record: %+v", entries)
	}
	if !f.woke(t) {
		t.Fatal("the next wake lost the chat's settings")
	}
}

// After an installation move's copy one entry lists the old and the new
// helper. A person's answer on the copy ends the copy's kept wake only: the
// old helper's unchanged rule still wakes the chat with its own settings.
func TestKeptWakeMismatchDropsOnlyThatSubject(t *testing.T) {
	f := newKeptWakeFlow(t)
	p, k := f.policy.policy, f.policy.kept()
	moved := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "Program Files", "helper.exe")}
	f.carry(t, true)
	var sources, rules []rwire.PolicyRule
	for _, resource := range []string{f.earlier, f.current} {
		sources = append(sources, rwire.PolicyRule{Subject: f.sender, Action: grants.ApplicationMessageStartAction, Resource: resource, Permit: true})
		rules = append(rules, rwire.PolicyRule{Subject: moved, Action: grants.ApplicationMessageStartAction, Resource: resource, Permit: true})
	}
	if _, _, err := p.EnsureRulesFromMove(f.run.ctx, sources, rules, rights.RuleEdit{By: f.policy.self(), Why: installedByAdministratorWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if entries := keptWakeEntries(t, f.policy); len(entries) != 1 || len(entries[0].Subjects) != 2 {
		t.Fatalf("the copy is not listed: %+v", entries)
	}
	if err := p.Revoke(moved, grants.ApplicationMessageStartAction, f.current); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(moved, grants.ApplicationMessageStartAction, f.current, true); err != nil {
		t.Fatal(err)
	}
	if k.holds(f.run.ctx, p, moved, grants.ApplicationMessageStartAction, f.current, f.program) {
		t.Fatal("the person's answer on the copy kept its wake")
	}
	if !f.woke(t) {
		t.Fatalf("the old helper lost its kept wake: %+v", keptWakeEntries(t, f.policy))
	}
}

// Another app's rule copy concerns no kept-wake entry: it neither creates
// the record nor fails when the record cannot be written.
func TestKeptWakeIgnoresOtherAppsCopies(t *testing.T) {
	f := newKeptWakeFlow(t)
	p, path := f.policy.policy, f.policy.kept().path
	from := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "app.exe")}
	to := rwire.Subject{Account: f.sender.Account, Program: filepath.Join(t.TempDir(), "Program Files", "app.exe")}
	if err := p.Set(from, grants.ApplicationMessageFullToolsAction, "app:other", true); err != nil {
		t.Fatal(err)
	}
	copyRule := func() error {
		source := rwire.PolicyRule{Subject: from, Action: grants.ApplicationMessageFullToolsAction, Resource: "app:other", Permit: true}
		rule := rwire.PolicyRule{Subject: to, Action: grants.ApplicationMessageFullToolsAction, Resource: "app:other", Permit: true}
		_, _, err := p.EnsureRulesFromMove(f.run.ctx, []rwire.PolicyRule{source}, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.policy.self(), Why: installedByAdministratorWhy}, func() error { return nil })
		return err
	}
	// Positive step: the copy is applied.
	if err := copyRule(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("another app's copy touched the record: %v", err)
	}
	if err := p.Revoke(to, grants.ApplicationMessageFullToolsAction, "app:other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyRule(); err != nil {
		t.Fatalf("an unwritable record stopped another app's copy: %v", err)
	}
	if read := p.ReadRule(to, grants.ApplicationMessageFullToolsAction, "app:other"); read.Record == nil || !read.Record.Rule.Permit {
		t.Fatalf("the copy was not applied: %+v", read)
	}
}

// A kept declaration that no longer reads keeps no carried level: only a
// definite "declares no wake" or a proven host-unlimited declaration keeps
// the permit the update carried.
func TestUnreadableDeclarationKeepsNoCarriedLevel(t *testing.T) {
	f := newKeptWakeFlow(t)
	f.carry(t, true)
	record := &messageRecord{Actor: f.actor}
	level := func() bool {
		return f.h.messageToolLevel(f.run.ctx, record, f.run.d.owner, exampleIntegrationApp, f.program, f.run.d.readReceiverWake(f.run.ctx, exampleIntegrationApp))
	}
	if !level() {
		t.Fatal("the carried permit gave no full level")
	}
	f.run.d.mu.Lock()
	file := f.run.d.v3.files[exampleIntegrationApp]
	file.Panel = []byte("{")
	f.run.d.v3.files[exampleIntegrationApp] = file
	f.run.d.mu.Unlock()
	if level() {
		t.Fatal("an unreadable declaration kept the carried level")
	}
}
