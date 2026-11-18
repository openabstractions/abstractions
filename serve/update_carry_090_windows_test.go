//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The 0.9.0 registrations of OpenAbstractions' own helpers, as 0.9.0's Panel
// built them in code. testdata/update-carry-090/declarations-090.json is the
// output of print090_test.go.txt beside it, run at commit 5cb45882b3:
//
//	git worktree add --detach .forks/w/print-090 5cb45882b3
//	cp serve/testdata/update-carry-090/print090_test.go.txt .forks/w/print-090/monitor/print090_test.go
//	cd .forks/w/print-090 && py -3.12 scripts/gotest.py monitor --run TestPrint090Declarations
//
// The program is left out: it is the helper's path on the computer.
// testdata/update-carry-090/opencode-090 is adopters/opencode/connector's
// application and Panel manifests at 5cb45882b3.
type declaration090 struct {
	Name  string
	Title string
}

func readDeclarations090(t *testing.T) map[string]declaration090 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "update-carry-090", "declarations-090.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]declaration090
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// updateCarryDecoder decodes an applications@3 manifest as the gateway's
// decoder does, without a held image.
func updateCarryDecoder(raw []byte, program string, _ *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return wire.ApplicationDescriptor{}, "", err
	}
	sum := sha256.Sum256(registrationwire.EncodeManifest(m))
	return wire.ApplicationDescriptor{Name: m.Name, Title: m.Title, Program: program}, hex.EncodeToString(sum[:]), nil
}

// updateCarryFile is the manifest file of a real declaration in this
// repository, registered at program. A JSON manifest with a "name" and the
// Panel manifest beside it, when there is one, are read as the installer ships them.
// acceptedImageHash is what Rights answers for an update it accepts: the
// SHA-256 of the program's image. An unsigned enrollment holds for those
// bytes and follows them.
func acceptedImageHash(t *testing.T, program string) string {
	t.Helper()
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func updateCarryFile(t *testing.T, folder, program string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(folder, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, digest, err := updateCarryDecoder(raw, program, nil)
	if err != nil {
		t.Fatalf("%s: %v", folder, err)
	}
	f := applicationV3ManifestFile{Raw: raw, Digest: digest, Source: applicationV3Source{Program: program, FileKey: applicationV3Hash(append([]byte(program), raw...)),
		Code: identity.Code{Trusted: true, Subject: "synthetic test provenance"}, Proof: identity.ProofBound}}
	// The image the registration names carries its own file key, as the
	// registration read from the held image records it.
	if h, err := fileid.Open(context.Background(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks}); err == nil {
		f.Source.FileKey = h.FileID().Key()
		_ = h.Close()
	}
	if panel, err := os.ReadFile(filepath.Join(folder, "panel-manifest.json")); err == nil {
		f.Panel = panel
	}
	return v, f
}

// enrollLegacy090 registers name as 0.9.0's Panel did, a legacy descriptor
// at program, and records the person's Keep through the question.
func enrollLegacy090(t *testing.T, run *selfRegisteredRun, d declaration090, program string) selfMark {
	t.Helper()
	if got := run.d.register(run.ctx, run.f.panel, wire.ApplicationDescriptor{Name: d.Name, Title: d.Title, Program: program}); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.0 registration of %s: %+v", d.Name, got)
	}
	agent1478Set(t, run, d.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, d.Name).ID, "keep")
	agent1478Wait(t, run, d.Name, "enrolled")
	return agentMoveMark(t, run, d.Name)
}

// takeOver090 replaces name's legacy entry with the installed helper's
// registration at program, as discovery's takeover does: the enrollment is
// read, the legacy entry goes, and the installed image registers.
func takeOver090(t *testing.T, run *selfRegisteredRun, name, from string, v wire.ApplicationDescriptor, f applicationV3ManifestFile) applicationV3RegistrationChange {
	t.Helper()
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	enrolled := run.d.readLegacyEnrollmentLocked(run.ctx, name)
	if outcome, err := run.d.removeLocked(run.ctx, name); outcome != wire.ApplicationOutcomeApplied {
		run.d.unlock()
		t.Fatalf("legacy entry: %s %v", outcome, err)
	}
	run.d.unlock()
	if enrolled == nil {
		t.Fatalf("%s's 0.9.0 enrollment was not read before its legacy entry went", name)
	}
	ctx := withLegacyEnrollment(withIntegrationTakeover(run.ctx, name, from, f.Source.Program), enrolled)
	return run.d.publishApplicationV3(ctx, v, f, "self", "")
}

// The 0.9.0 to 0.9.1 update of OpenAbstractions for Claude, Codex and
// OpenCode: each helper's 0.9.0 registration, built in code, carries its
// enrollment to the 0.9.1 helper's manifest with no question. The person's
// answer and its Asks record stay, the row reads enrolled, and the new title
// is one Activity line.
func TestNinetyZeroHelpersStayConnectedAfterTheUpdate(t *testing.T) {
	declarations := readDeclarations090(t)
	helpers := map[string]string{
		"claude":   privateInput(t, "..", "adopters", "claude", "manifest"),
		"codex":    filepath.Join("testdata", "agent-helpers", "oa-codex-integration"),
		"opencode": privateInput(t, "..", "adopters", "opencode", "integration", "manifest"),
	}
	for party, folder := range helpers {
		t.Run(party, func(t *testing.T) {
			old, ok := declarations[party]
			if !ok {
				t.Fatalf("no 0.9.0 declaration of %s", party)
			}
			machine, user, _ := movedInstall(t)
			from, to := filepath.Join(user, "provider.exe"), filepath.Join(machine, "provider.exe")
			run := agent1478Fixture(t)
			if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
				t.Fatal(err)
			}
			before := enrollLegacy090(t, run, old, from)
			var lines []string
			run.d.activity = func(_, msg string, _ map[string]string) { lines = append(lines, msg) }
			v, f := updateCarryFile(t, folder, to)
			if v.Name != old.Name {
				t.Fatalf("0.9.1 helper %q continues 0.9.0's %q", v.Name, old.Name)
			}
			if out := takeOver090(t, run, old.Name, from, v, f); out.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("0.9.1 registration: %+v", out)
			}
			got := run.d.readAgentEnrollment(run.ctx, run.f.panel, old.Name)
			if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled || !identity.SameSubjectProgram(got.Enrollment.Program, to) {
				t.Fatalf("after the update: %s", enrollmentText(got))
			}
			after := agentMoveMark(t, run, old.Name)
			if after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs || after.Agent.AnsweredBy != before.Agent.AnsweredBy {
				t.Fatalf("the person's answer changed: %+v", after.Agent)
			}
			// Admission reads the Asks record the mark names next: the
			// answer given in 0.9.0 still binds the carried mark.
			record, found, err := run.f.a.book.ApplicationRecord(after.Question)
			if err != nil || !found || !agentPersonAnswer(after, record) {
				t.Fatalf("the 0.9.0 answer does not admit the carried mark: found=%t err=%v", found, err)
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Fatal("the update asked the person", open[0].Key)
			}
			if old.Title != v.Title && (len(lines) != 1 || lines[0] != old.Title+" was updated and is now called "+v.Title+".") {
				t.Fatalf("activity: %q", lines)
			}
		})
	}
}

// OpenCode's 0.9.0 declaration, read from adopters/opencode/connector at
// 5cb45882b3, updated in place to this repository's manifest: its requests
// grew, its title may change, and the enrollment carries with no answer.
func TestMakerUpdateThatGrowsKeepsAllowedCalls(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	v0, f0 := updateCarryFile(t, filepath.Join("testdata", "update-carry-090", "opencode-090"), program)
	if out := run.d.publishApplicationV3(run.ctx, v0, f0, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.0 registration: %+v", out)
	}
	agent1478Set(t, run, v0.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, v0.Name).ID, "keep")
	agent1478Wait(t, run, v0.Name, "enrolled")
	before := agentMoveMark(t, run, v0.Name)
	v1, f1 := updateCarryFile(t, privateInput(t, "..", "adopters", "opencode", "connector"), program)
	if strings.Count(string(f1.Raw), `"action"`) <= strings.Count(string(f0.Raw), `"action"`) {
		t.Fatal("the 0.9.1 manifest asks for no more than 0.9.0's")
	}
	// Rights accepted the updated image as the same app.
	f1.continues = acceptedImageHash(t, f1.Source.Program)
	if out := run.d.publishApplicationV3(run.ctx, v1, f1, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.1 registration: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, v1.Name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the grown update ended the enrollment: %+v", got)
	}
	after := agentMoveMark(t, run, v1.Name)
	if after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs {
		t.Fatalf("the person's answer changed: %+v", after.Agent)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the grown update asked the person", open[0].Key)
	}
}

// A different program registering under an enrolled app's name is a new
// registration: the enrollment stays with the program the person answered.
func TestMakerUpdateFromAnotherImageIsANewRegistration(t *testing.T) {
	machine, user, _ := movedInstall(t)
	program, stranger := filepath.Join(user, "provider.exe"), filepath.Join(machine, "picture.exe")
	run := agentMoveFixture(t, "strangeragent", program)
	before := agentMoveMark(t, run, "strangeragent")
	v, f := registration1459File(t, "strangeragent", stranger, "Moved agent")
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("another program took the name: %+v", out)
	}
	after := agentMoveMark(t, run, "strangeragent")
	if after.Program != before.Program || after.Agent.Binding != before.Agent.Binding {
		t.Fatalf("the enrollment moved to another program: %+v", after)
	}
}

// enrollV3 registers the manifest in folder at program and records the
// person's Keep through the question.
func enrollV3(t *testing.T, run *selfRegisteredRun, folder, program string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	v, f := updateCarryFile(t, folder, program)
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	agent1478Set(t, run, v.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, v.Name).ID, "keep")
	agent1478Wait(t, run, v.Name, "enrolled")
	return v, f
}

// An update that drops agent_host waits for nothing: the enrollment carries,
// and the runtime is told the host was dropped, so answering stops. A
// stranger's registration under the name afterwards is a new registration.
func TestDroppedHostCarries(t *testing.T) {
	machine, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	v, f := enrollV3(t, run, privateInput(t, "..", "adopters", "claude", "manifest"), program)
	var carried []agentHostCarry
	run.d.agentHostCarried = func(_ context.Context, c agentHostCarry) { carried = append(carried, c) }
	dropped := f
	var panel map[string]json.RawMessage
	if err := json.Unmarshal(f.Panel, &panel); err != nil {
		t.Fatal(err)
	}
	delete(panel, "agent_host")
	raw, err := json.Marshal(panel)
	if err != nil {
		t.Fatal(err)
	}
	dropped.Panel = raw
	dropped.Source.FileKey = replaceImage(t, dropped.Source.Program)
	dropped.continues = acceptedImageHash(t, dropped.Source.Program)
	if out := run.d.publishApplicationV3(run.ctx, v, dropped, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("update without agent_host: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, v.Name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("a dropped host stopped the connection: %+v", got)
	}
	if len(carried) != 1 || carried[0].change() != "dropped" || carried[0].name != v.Name {
		t.Fatalf("host change handed to the runtime: %+v", carried)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the update asked the person", open[0].Key)
	}
	stranger := filepath.Join(machine, "picture.exe")
	sv, sf := updateCarryFile(t, privateInput(t, "..", "adopters", "claude", "manifest"), stranger)
	if out := run.d.publishApplicationV3(run.ctx, sv, sf, "self", ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("a stranger took the name: %+v", out)
	}
	if after := agentMoveMark(t, run, v.Name); !identity.SameSubjectProgram(after.Program, program) {
		t.Fatalf("the enrollment moved to the stranger: %+v", after)
	}
}

// An update whose agent_host has another signer carries the connection and
// hands the change to the runtime, which holds only answering.
func TestChangedHostCarriesTheConnection(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	v, f := enrollV3(t, run, privateInput(t, "..", "adopters", "claude", "manifest"), program)
	var carried []agentHostCarry
	run.d.agentHostCarried = func(_ context.Context, c agentHostCarry) { carried = append(carried, c) }
	changed := f
	changed.Panel = []byte(strings.Replace(string(f.Panel), "authenticode-dn-sha256:a9", "authenticode-dn-sha256:b9", 1))
	changed.Source.FileKey = replaceImage(t, changed.Source.Program)
	changed.continues = acceptedImageHash(t, changed.Source.Program)
	if out := run.d.publishApplicationV3(run.ctx, v, changed, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("update with another host signer: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, v.Name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("a changed host stopped the connection: %+v", got)
	}
	if len(carried) != 1 || carried[0].change() != "changed" {
		t.Fatalf("host change handed to the runtime: %+v", carried)
	}
}

// lowerClassUpdate enrolls Claude's helper, lets grant set rules, then
// publishes an update that lowers connection.update to read and adds
// connection.status as reveal, plus a destroy and a send command. It
// returns the update's Activity lines about commands.
func lowerClassUpdate(t *testing.T, grant func(run *selfRegisteredRun, name string)) (*selfRegisteredRun, []string) {
	t.Helper()
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	if run.d.connectRules == nil {
		run.d.connectRules = run.f.a.rights
	}
	folder := privateInput(t, "..", "adopters", "claude", "manifest")
	v, f := enrollV3(t, run, folder, program)
	grant(run, v.Name)
	var lines []string
	run.d.activity = func(event, msg string, _ map[string]string) {
		if event == "application.updated.command" {
			lines = append(lines, msg)
		}
	}
	var manifest map[string]any
	if err := json.Unmarshal(f.Raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["offers"] = map[string]any{"version": "appmodel@1", "commands": []map[string]string{
		{"name": "connection.update", "class": "read"},
		{"name": "connection.remove", "class": "destroy"},
		{"name": "connection.status", "class": "reveal"},
		{"name": "connection.reset", "class": "send"},
	}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	next := f
	next.Raw = raw
	if _, digest, err := updateCarryDecoder(raw, program, nil); err != nil {
		t.Fatal(err)
	} else {
		next.Digest = digest
	}
	next.Source.FileKey = applicationV3Hash([]byte("lowered class image"))
	next.continues = applicationV3Hash(raw)
	if out := run.d.publishApplicationV3(run.ctx, v, next, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("update: %+v", out)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the update asked the person", open[0].Key)
	}
	return run, lines
}

// A lowered or added command that no other app's grant covers is only
// logged.
func TestLoweredClassWithoutACoveringGrantIsLogOnly(t *testing.T) {
	if _, lines := lowerClassUpdate(t, func(*selfRegisteredRun, string) {}); len(lines) != 0 {
		t.Fatalf("activity: %q", lines)
	}
}

// Another app whose grants cover more commands after the update is named
// in one line with the count.
func TestLoweredClassUnderAnotherAppsGrantNamesThatApp(t *testing.T) {
	_, lines := lowerClassUpdate(t, func(run *selfRegisteredRun, name string) {
		other := rwire.Subject{Account: run.d.owner, Program: `C:\Users\person\AppData\Local\Programs\Sketch\sketch.exe`}
		for _, class := range []string{"read", "reveal", "destroy"} {
			if err := run.f.a.rights.policy.RegisterAction("abstraction.facade/command." + class); err != nil {
				t.Fatal(err)
			}
			if err := run.f.a.rights.policy.Set(other, "abstraction.facade/command."+class, "app:"+name, true); err != nil {
				t.Fatal(err)
			}
		}
	})
	if want := "After an update, sketch can use 2 more Claude integration commands without asking you."; strings.Join(lines, "\n") != want {
		t.Fatalf("activity: %q\nwant: %q", lines, want)
	}
}

// grantSketchClasses writes subject's Allow on name's read, reveal and destroy
// classes, each for edit's lifetime.
func grantSketchClasses(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, name string, ttl time.Duration) {
	t.Helper()
	p := run.f.a.rights.policy
	permit := true
	for _, class := range []string{"read", "reveal", "destroy"} {
		action := "abstraction.facade/command." + class
		if err := p.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
		rev, err := p.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		edit, err := p.ChangeRule(rev.Revision, subject, action, "app:"+name, rights.RuleEdit{By: subject, Permit: &permit, TTL: ttl}, func() error { return nil })
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("grant %s: %+v %v", class, edit, err)
		}
	}
}

// An Allow past its expiry and an Allow of another account write no line.
func TestUpdateLineSkipsExpiredAndOtherAccountGrants(t *testing.T) {
	sketch := `C:\Users\person\AppData\Local\Programs\Sketch\sketch.exe`
	_, lines := lowerClassUpdate(t, func(run *selfRegisteredRun, name string) {
		p := run.f.a.rights.policy
		p.Clock = func() time.Time { return time.Now().Add(-48 * time.Hour) }
		grantSketchClasses(t, run, rwire.Subject{Account: run.d.owner, Program: sketch}, name, time.Hour)
		p.Clock = nil
		grantSketchClasses(t, run, rwire.Subject{Account: "another account", Program: sketch}, name, 0)
	})
	if len(lines) != 0 {
		t.Fatalf("activity: %q", lines)
	}
}

// An Allow in force on one command of the class the update gives it writes
// one line.
func TestUpdateLineCountsACommandGrant(t *testing.T) {
	_, lines := lowerClassUpdate(t, func(run *selfRegisteredRun, name string) {
		other := rwire.Subject{Account: run.d.owner, Program: `C:\Users\person\AppData\Local\Programs\Sketch\sketch.exe`}
		p := run.f.a.rights.policy
		if _, ok := p.Definitions.SelectorDefinition(rwire.PermissionKey{Action: "abstraction.facade/command.reveal", ResourceProfile: grants.AppCommandProfile}); !ok {
			catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
			if err != nil {
				t.Fatal(err)
			}
			p.Definitions = catalog
		}
		if err := p.RegisterAction("abstraction.facade/command.reveal"); err != nil {
			t.Fatal(err)
		}
		selection, err := grants.AppCommandSelection("abstraction.facade/command.reveal", grants.AppCommandTarget{App: name, Command: "connection.status"})
		if err != nil {
			t.Fatal(err)
		}
		rev, err := p.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		edit, err := p.SetSelectorRuleContext(t.Context(), rev.Revision, rwire.SelectorRule{Subject: other, Selection: selection, Permit: true},
			rights.RuleEdit{By: other}, func() error { return nil })
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("command Allow: %+v %v", edit, err)
		}
	})
	if want := "After an update, sketch can use one more Claude integration command without asking you."; strings.Join(lines, "\n") != want {
		t.Fatalf("activity: %q\nwant: %q", lines, want)
	}
}

// Two apps declare one host program. One app's update changes its host's
// signer; the host keeps its right to answer, which the other app's
// connection still uses.
func TestSharedHostKeepsAnsweringForTheOtherApp(t *testing.T) {
	machine, user, _ := movedInstall(t)
	run := agent1478Fixture(t)
	hosts := t.TempDir()
	before := agentHostPath
	agentHostPath = func(declared string) (string, bool) { return filepath.Join(hosts, filepath.FromSlash(declared)), true }
	t.Cleanup(func() { agentHostPath = before })
	claude := privateInput(t, "..", "adopters", "claude", "manifest")
	v, _ := enrollV3(t, run, claude, filepath.Join(user, "provider.exe"))
	// A second app whose Panel manifest declares the same host program.
	codexFolder := t.TempDir()
	for _, name := range []string{"application-manifest.json", "panel-manifest.json"} {
		raw, err := os.ReadFile(filepath.Join(filepath.Join("testdata", "agent-helpers", "oa-codex-integration"), name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "panel-manifest.json" {
			raw, err = os.ReadFile(filepath.Join(claude, name))
			if err != nil {
				t.Fatal(err)
			}
			raw = []byte(strings.Replace(string(raw), `"oa-claude-integration"`, `"oa-codex-integration"`, 1))
		}
		if err := os.WriteFile(filepath.Join(codexFolder, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other, of := updateCarryFile(t, codexFolder, filepath.Join(machine, "picture.exe"))
	if out := run.d.publishApplicationV3(run.ctx, other, of, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("second app: %+v", out)
	}
	r := run.f.a.rights
	r.applications = run.d
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	shared := run.d.keptAgentHostForTest(v.Name)
	if shared == nil {
		t.Fatal("the first app declares no host")
	}
	program, _ := agentHostPath(shared.Program)
	subject := rwire.Subject{Account: r.owner, Program: program}
	if err := r.policy.Set(subject, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	changed := *shared
	changed.Signer = "authenticode-dn-sha256:" + strings.Repeat("b", 64)
	r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: shared, after: &changed})
	got := r.policy.ReadRule(subject, rights.MetaAnswerAction, rights.MetaScopeApps)
	if got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the shared host lost the right to answer another app uses: %+v", got)
	}
}

// keptAgentHostForTest is name's kept agent_host under the directory lock.
func (d *applicationDirectory) keptAgentHostForTest(name string) *registrationwire.AgentHost {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.keptAgentHostLocked(name)
}

// An update with the same requests and a new image stays connected, asks
// nothing and writes no update line.
func TestMakerUpdateWithSameRequestsStaysConnected(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	v, f := enrollV3(t, run, privateInput(t, "..", "adopters", "claude", "manifest"), program)
	before := agentMoveMark(t, run, v.Name)
	var lines []string
	run.d.activity = func(_, msg string, _ map[string]string) { lines = append(lines, msg) }
	next := f
	next.Source.FileKey = replaceImage(t, next.Source.Program)
	next.continues = acceptedImageHash(t, next.Source.Program)
	if out := run.d.publishApplicationV3(run.ctx, v, next, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("update: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, v.Name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the update ended the enrollment: %+v", got)
	}
	if after := agentMoveMark(t, run, v.Name); after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs || after.ProgramKey != next.Source.FileKey {
		t.Fatalf("the mark did not follow the image: %+v", after)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the update asked the person", open[0].Key)
	}
	if len(lines) != 0 {
		t.Fatalf("activity: %q", lines)
	}
}

// A request the update added is not allowed yet. It is asked at its first
// use through its own question, and the connection stays.
func TestAddedRequestAsksAtFirstUse(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agent1478Fixture(t)
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	v0, f0 := updateCarryFile(t, filepath.Join("testdata", "update-carry-090", "opencode-090"), program)
	if out := run.d.publishApplicationV3(run.ctx, v0, f0, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.0 registration: %+v", out)
	}
	agent1478Set(t, run, v0.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, v0.Name).ID, "keep")
	agent1478Wait(t, run, v0.Name, "enrolled")
	v1, f1 := updateCarryFile(t, privateInput(t, "..", "adopters", "opencode", "connector"), program)
	f1.continues = acceptedImageHash(t, f1.Source.Program)
	if out := run.d.publishApplicationV3(run.ctx, v1, f1, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.1 registration: %+v", out)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the update itself asked the person", open[0].Key)
	}
	// Of the requests 0.9.1 adds, one that the catalogue asks at its first use.
	action, resource := "", ""
	for _, r := range [][2]string{{"abstraction.router/inventory.read", "abstraction.router/inventory"}, {"abstraction.logging/history.read", "abstraction.logging/runtime"},
		{"abstraction.resource/hold", "memory"}, {"abstraction.resource/hold", "awake"}, {"abstraction.asks/notification.post", "account"}} {
		if grants.FirstUseMode(r[0], r[1]) == rwire.PermissionFirstUseExact && strings.Contains(string(f1.Raw), r[0]) && !strings.Contains(string(f0.Raw), r[0]) {
			action, resource = r[0], r[1]
			break
		}
	}
	if action == "" {
		t.Fatal("no request the update added is asked at first use")
	}
	// The service that owns the action registers it at start.
	if err := run.f.a.rights.policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}
	if d := run.f.a.rights.decide(run.ctx, subject, action, resource); d.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("the added request %s was decided without the person: %s", action, d.Outcome)
	}
	if id := run.f.a.admitFirstUse(run.ctx, subject, nil, action, resource); id == "" {
		t.Fatal("the added request's first use asked nothing")
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, v1.Name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("asking for the added request ended the connection: %+v", got)
	}
}

func enrollmentText(r applications.AgentEnrollmentResult) string {
	if r.Enrollment == nil {
		return "no enrollment"
	}
	return fmt.Sprintf("%+v", *r.Enrollment)
}

// replaceImage installs a new image at program as an installer does, a new
// file renamed over the old one, and returns the new file's key.
func replaceImage(t *testing.T, program string) string {
	t.Helper()
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	staged := program + ".new"
	if err := os.WriteFile(staged, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, program); err != nil {
		t.Fatal(err)
	}
	h, err := fileid.Open(context.Background(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	return h.FileID().Key()
}

// A helper whose agent_host names a registered app shows that app's title.
// The update from 0.9.0 renames the helper's own title, but the shown title
// stays the host's, and Activity gets no rename line.
func TestHelperUnderItsHostWritesNoRename(t *testing.T) {
	old, ok := readDeclarations090(t)["opencode"]
	if !ok {
		t.Fatal("no 0.9.0 declaration of opencode")
	}
	machine, user, _ := movedInstall(t)
	from, to := filepath.Join(user, "provider.exe"), filepath.Join(machine, "provider.exe")
	host := filepath.Join(user, "OpenCode", "OpenCode.exe")
	saved := agentHostPath
	agentHostPath = func(string) (string, bool) { return host, true }
	t.Cleanup(func() { agentHostPath = saved })
	run := agent1478Fixture(t)
	// The released helper is OpenAbstractions' own publisher's signed image
	// in the integrations folder of its name, whose agent_host is honoured.
	savedHonoured := agentHostHonoured
	agentHostHonoured = func(string, applicationV3Source) bool { return true }
	t.Cleanup(func() { agentHostHonoured = savedHonoured })
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	enrollLegacy090(t, run, old, from)
	run.d.mu.Lock()
	run.d.descriptors["opencode"] = wire.ApplicationDescriptor{Name: "opencode", Program: host, Title: old.Title}
	run.d.mu.Unlock()
	var lines []string
	run.d.activity = func(_, msg string, _ map[string]string) { lines = append(lines, msg) }
	v, f := updateCarryFile(t, privateInput(t, "..", "adopters", "opencode", "integration", "manifest"), to)
	if v.Title == old.Title {
		t.Fatalf("the update keeps the title %q, so it proves nothing", v.Title)
	}
	if out := takeOver090(t, run, old.Name, from, v, f); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.1 registration: %+v", out)
	}
	if len(lines) != 0 {
		t.Fatalf("activity: %q", lines)
	}
}

// An integration of another maker in the administrator's integrations folder
// declares a registered app's program as its agent_host and shows that
// app's title. A second app declaring the same host from a user folder shows
// its own title.
func TestHonouredAgentHostOfAnotherMakerShowsTheHostTitle(t *testing.T) {
	root := t.TempDir()
	machine, check := oasetup.IntegrationMachineRoot, integrationMachineCheck
	oasetup.IntegrationMachineRoot = func() string { return root }
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, integrationMachineCheck = machine, check })
	host := `C:\Users\person\AppData\Local\Programs\Claude\claude.exe`
	saved := agentHostPath
	agentHostPath = func(string) (string, bool) { return host, true }
	t.Cleanup(func() { agentHostPath = saved })
	run := agent1478Fixture(t)
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	register := func(name, title, dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(dir, name+".exe")
		write := func(file, text string) {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(name+".exe", "MZ")
		write("application-manifest.json", `{"version":"applications@3","name":"`+name+`","title":"`+title+`","description":"A test helper.","offers":{"version":"appmodel@1","commands":[]},`+
			`"host":{"arguments":["--oa-instance"],"readiness_deadline_ms":15000},"script_host":false,"requests":[],"network":{"hosts":[]},"needs":{"files":[],"models":[]},"purpose":"","verbs":[]}`)
		write("panel-manifest.json", `{"name":"`+name+`","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},`+
			`"agent_host":{"program":"Programs/Claude/claude.exe","signer":"authenticode-dn-sha256:`+strings.Repeat("ab", 32)+`"}}`)
		v, f := updateCarryFile(t, dir, program)
		if out := run.d.publishApplicationV3(run.ctx, v, f, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("%s registration: %+v", name, out)
		}
		run.d.mu.RLock()
		state := run.d.v3.entries[name].State
		run.d.mu.RUnlock()
		if state != "enabled" {
			t.Fatalf("%s is %s", name, state)
		}
	}
	register("drafts-helper", "Drafts helper", filepath.Join(root, "drafts-helper"))
	register("copycat", "Copycat", filepath.Join(t.TempDir(), "copycat"))
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	run.d.descriptors["claude"] = wire.ApplicationDescriptor{Name: "claude", Program: host, Title: "Claude"}
	if got := run.d.shownTitleLocked("drafts-helper", "Drafts helper"); got != "Claude" {
		t.Fatalf("the honoured integration shows %q", got)
	}
	if got := run.d.shownTitleLocked("copycat", "Copycat"); got != "Copycat" {
		t.Fatalf("the user-folder app shows %q", got)
	}
}
