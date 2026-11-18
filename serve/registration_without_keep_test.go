package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// keepQuestion admits a Keep question about name the way a 0.9.0 runtime
// did, for the state a 0.9.1 start migrates.
func keepQuestion(t *testing.T, run *selfRegisteredRun, name, program string) string {
	t.Helper()
	key, err := selfRegisteredRequestKey()
	if err != nil {
		t.Fatal(err)
	}
	record, outcome, err := run.f.a.book.AskApplicationFrom(run.f.a.scope, run.f.a.display, key, asks.SelfRegisteredKey,
		map[string]string{"program": program, "title": name}, listen.Seen{Why: "0.9.0 fixture"}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		t.Fatalf("admitting the 0.9.0 Keep question: %s %v", outcome, err)
	}
	return record.ID
}

// openKeepQuestions lists the open self-registration questions.
func openKeepQuestions(run *selfRegisteredRun) []string {
	var ids []string
	for _, r := range run.f.a.book.List(true) {
		if r.Key == asks.SelfRegisteredKey {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// The first 0.9.1 start registers what a 0.9.0 state folder left waiting for
// a Keep: an unconfirmed applications@2 entry and a pending applications@3
// entry become registered beside an entry the person had kept, their rules
// stay as they were, their open questions are retired with no answer, and the
// start raises no question. A move request lived in memory only and is gone
// after any restart.
func TestNoKeepMigration(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f

	// 0.9.0 state: an applications@2 entry with its unconfirmed mark and
	// question.
	legacyProgram := f.comfy.Program
	editor := wire.ApplicationDescriptor{Name: "editor", Program: legacyProgram, Title: "Editor", StartGuidance: "Open"}
	mark := newSelfMark(legacyProgram, asks.Publisher{})
	mark.ProgramKey = identity.ProgramKey(legacyProgram)
	if r := d.addDescriptor(ctx, editor, &mark); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	legacyQuestion := keepQuestion(t, run, "editor", legacyProgram)
	if !d.setQuestion(ctx, "editor", legacyProgram, legacyQuestion) {
		t.Fatal("the 0.9.0 question was not recorded")
	}
	// A kept applications@3 entry, and a pending one with its question.
	kept := registration1459Publish(t, d, "kept", registration1459Program("kept.exe"), "Kept", "self", "")
	waitingProgram := registration1459Program("waiting.exe")
	registration1459Publish(t, d, "waiting", waitingProgram, "Waiting", "self", "")
	nativeQuestion := keepQuestion(t, run, "waiting", waitingProgram)
	if !d.lock(ctx) {
		t.Fatal("lock")
	}
	err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		next := map[string]applicationV3Registration{}
		for name, e := range d.v3.entries {
			next[name] = e
		}
		e := next["waiting"]
		e.State, e.Question = "pending", nativeQuestion
		next["waiting"] = e
		return d.v3.persistLocked(ctx, next)
	})
	d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	// A rule the person made for the waiting program.
	waiting := f.comfy
	waiting.Program = waitingProgram
	if err := f.a.rights.policy.Set(waiting, ActionApplicationManage, "account", false); err != nil {
		t.Fatal(err)
	}
	before := f.a.rights.policy.ReadRule(waiting, ActionApplicationManage, "account")

	run.start(t)
	d = run.d

	if _, unconfirmed := d.unconfirmed["editor"]; unconfirmed || d.descriptors["editor"].Program != legacyProgram {
		t.Fatalf("the applications@2 entry still waits: %+v", d.unconfirmed)
	}
	if e := d.v3.entries["waiting"]; e.State != "enabled" || e.Question != "" {
		t.Fatalf("the applications@3 entry still waits: %+v", e)
	}
	if e := d.v3.entries["kept"]; e.State != "enabled" || e.Revision != kept {
		t.Fatalf("the kept entry changed: %+v", e)
	}
	after := f.a.rights.policy.ReadRule(waiting, ActionApplicationManage, "account")
	if after.Revision != before.Revision || after.Record == nil || after.Record.Rule.Permit {
		t.Fatalf("the migration changed a rule: %+v then %+v", before, after)
	}
	for _, id := range []string{legacyQuestion, nativeQuestion} {
		if record, found, err := f.a.book.ApplicationRecord(id); err != nil || found && record.Pending() {
			t.Fatalf("the Keep question %s is still open: %+v %v", id, record, err)
		}
	}
	if open := openKeepQuestions(run); len(open) != 0 {
		t.Fatalf("the start raised questions: %v", open)
	}
	// A second start finds nothing to repair.
	run.start(t)
	if len(run.d.keepRetired) != 0 || run.d.v3.entries["waiting"].State != "enabled" {
		t.Fatal("the second start repaired again")
	}
}

// A self-registration is registered at once and raises no question, and the
// deprecated AskConfirmation answers applied and asks nothing.
func TestSelfRegistrationRegistersWithoutQuestion(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	editor := wire.ApplicationDescriptor{Name: "editor", Program: f.comfy.Program, Title: "Editor", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, editor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if _, unconfirmed := d.unconfirmed["editor"]; unconfirmed {
		t.Fatal("the applications@2 entry waits for a Keep")
	}
	registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "self", "")
	if state := d.v3.entries["native"].State; state != "enabled" {
		t.Fatalf("the applications@3 entry reads %s", state)
	}
	for _, name := range []string{"editor", "native"} {
		if r := d.askConfirmation(ctx, f.panel, name); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("AskConfirmation %s: %+v", name, r)
		}
	}
	if open := openKeepQuestions(run); len(open) != 0 {
		t.Fatalf("registration raised questions: %v", open)
	}
	// Register stays create-only: another program reads conflict, with
	// reason program on applications@3.
	other := f.lemonade
	if r := d.register(ctx, other, wire.ApplicationDescriptor{Name: "editor", Program: other.Program, Title: "Editor", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatalf("another program took the name: %+v", r)
	}
	v, file := registration1459File(t, "native", registration1459Program("other.exe"), "Native")
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeConflict || r.Reason != "program" {
		t.Fatalf("another program took the native name: %+v", r)
	}
}

// A catalogue app's name registers only from a program proving the
// publisher Setup's catalogue names for it: the vendor's pin for OpenCode,
// OA's own signer for the Claude and Codex entries OA publishes. A title that
// reads as a catalogue app's is refused from any other program, whatever its
// case, spacing or look-alike letters. Threat: an unsigned program registers
// as "notes" titled "OpenCode" and its questions read "OpenCode wants...".
func TestCatalogueNameNeedsItsPublisher(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	official, ok := product.OfficialAgentProgram("opencode")
	if !ok {
		t.Fatal("the catalogue names no OpenCode publisher")
	}
	const oaSigner = "OpenAbstractions test signer"
	ownSigner := ""
	saved := catalogueOwnSigner
	catalogueOwnSigner = func() (string, bool) { return ownSigner, ownSigner != "" }
	t.Cleanup(func() { catalogueOwnSigner = saved })
	unsigned := func(name, title string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
		v, file := registration1459File(t, name, registration1459Program(name+".exe"), title)
		file.Source.Code, file.Source.Proof = identity.Code{}, identity.ProofUnsigned
		file.Image, file.ImageSize = strings.Repeat("c", 64), 1
		return v, file
	}
	signedBy := func(name, title, signer string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
		v, file := registration1459File(t, name, registration1459Program(name+".exe"), title)
		file.Source.Code = identity.Code{Trusted: true, Subject: signer}
		return v, file
	}
	// The roster's own rule governs the exact declaration name; a name that
	// folds to it reads forbidden.
	v, file := unsigned("opencode", "Code editor")
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "signed_source" {
		t.Fatalf("an unsigned program registered opencode: %+v", r)
	}
	for _, name := range []string{"open-code", "open_code", "c-laude", "co-dex"} {
		v, file := unsigned(name, "Code editor")
		if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "program" {
			t.Fatalf("an unsigned program registered %q: %+v", name, r)
		}
	}
	// A title that reads as a catalogue app is refused under any name.
	for _, title := range []string{"OpenCode", "Open Code Helper", "CIaude", "Сlаudе", "Codeх"} {
		v, file := unsigned("notes", title)
		if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
			t.Fatalf("an unsigned program registered the title %q: %+v", title, r)
		}
	}
	// Claude's entry is OA's: another publisher's program, and any program
	// while the runtime has no signer of its own, is refused; OA's signer
	// registers it.
	v, file = signedBy("c-laude", "Helper", oaSigner)
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "program" {
		t.Fatalf("c-laude registered while the runtime has no signer: %+v", r)
	}
	// The exact roster names keep the roster's rule: with no signer of the
	// runtime's own, as on macOS and Linux, Setup registers the Claude and
	// Codex declarations under their titles.
	for name, title := range map[string]string{"claude": "Claude", "codex": "Codex"} {
		v, file := registration1459File(t, name, registration1459Program(name+"-connector.exe"), title)
		if r := d.publishApplicationV3(ctx, v, file, "operator", ""); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("Setup could not register the %s declaration without OA's signer: %+v", name, r)
		}
	}
	ownSigner = oaSigner
	v, file = signedBy("c-laude", "Helper", "Another publisher")
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "program" {
		t.Fatalf("another publisher registered c-laude: %+v", r)
	}
	v, file = signedBy("c-laude", "Claude helper", oaSigner)
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("OA's signer could not register c-laude: %+v", r)
	}
	// The applications@2 path reads the same pin and decides the same way.
	d.legacyPin = func(context.Context, string) (applicationLegacyPin, error) {
		return applicationLegacyPin{Program: f.comfy.Program, Proof: identity.ProofUnsigned, Image: strings.Repeat("a", 64), ImageSize: 1}, nil
	}
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "opencode", Program: f.comfy.Program, Title: "Coder", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "program" {
		t.Fatalf("applications@2 registered opencode from an unsigned program: %+v", r)
	}
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "OpenCode", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
		t.Fatalf("applications@2 registered the title OpenCode from an unsigned program: %+v", r)
	}
	// The official publisher's program registers it.
	d.legacyPin = func(context.Context, string) (applicationLegacyPin, error) {
		return applicationLegacyPin{Program: f.comfy.Program, Code: identity.Code{Trusted: true, Subject: official.Signer}, Proof: identity.ProofBound}, nil
	}
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "opencode", Program: f.comfy.Program, Title: "OpenCode", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the official program could not register opencode: %+v", r)
	}
	// Other names are first come.
	v, file = unsigned("mytool", "My Tool")
	if r := d.publishApplicationV3(ctx, v, file, "self", ""); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("a plain name was refused: %+v", r)
	}
}

// An entry a 0.9.0 runtime left waiting under a title that reads as a
// catalogue app stays waiting at the first 0.9.1 start, on both paths, while
// a plain waiting entry is registered. Threat: the migration would otherwise
// register a look-alike the registration itself refuses.
func TestWaitingLookAlikeStaysWaiting(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	saved := catalogueOwnSigner
	catalogueOwnSigner = func() (string, bool) { return "", false }
	t.Cleanup(func() { catalogueOwnSigner = saved })

	// applications@2: an unconfirmed entry titled OpenCode with no pin.
	mark := newSelfMark(f.comfy.Program, asks.Publisher{})
	mark.ProgramKey = identity.ProgramKey(f.comfy.Program)
	lookAlike := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "OpenCode", StartGuidance: "Open"}
	if r := d.addDescriptor(ctx, lookAlike, &mark); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	// applications@3: a look-alike a 0.9.0 runtime accepted, and a plain
	// entry, both left waiting.
	proven := catalogueProgramProven
	catalogueProgramProven = func(identity.Code, identity.Proof, string) bool { return true }
	registration1459Publish(t, d, "helper", registration1459Program("helper.exe"), "Claude Helper", "self", "")
	catalogueProgramProven = proven
	registration1459Publish(t, d, "plain", registration1459Program("plain.exe"), "Plain", "self", "")
	if !d.lock(ctx) {
		t.Fatal("lock")
	}
	err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		next := maps.Clone(d.v3.entries)
		for _, name := range []string{"helper", "plain"} {
			e := next[name]
			e.State = "pending"
			next[name] = e
		}
		return d.v3.persistLocked(ctx, next)
	})
	d.unlock()
	if err != nil {
		t.Fatal(err)
	}

	run.start(t)
	d = run.d
	if mark, waiting := d.unconfirmed["notes"]; !waiting || !mark.genericPending() {
		t.Fatalf("the applications@2 look-alike was registered: %+v", d.unconfirmed)
	}
	if state := d.v3.entries["helper"].State; state != "pending" {
		t.Fatalf("the applications@3 look-alike reads %s", state)
	}
	if state := d.v3.entries["plain"].State; state != "enabled" {
		t.Fatalf("the plain waiting entry reads %s", state)
	}
}

// The person's Connect click records the registration it matched as OA's
// integration image and asks nothing.
func TestConnectEnrollsWithoutQuestion(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	d.connectPanel = func(program string) bool { return program == f.panel.Program }
	program := registration1459Program("editor.exe")
	pin := strings.Repeat("b", 64)
	if r := d.expectConnect(ctx, f.panel, applications.ConnectExpectation{Application: "editor", Program: program, SHA256: pin}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	revision := registration1459Publish(t, d, "editor", program, "Editor", "self", "")
	if !d.matchConnect(ctx, "editor", revision, program, pin, d.v3.files["editor"].Source.FileKey) {
		t.Fatal("the Connect click did not match its registration")
	}
	raw, err := os.ReadFile(filepath.Join(d.dir, connectKeptFile))
	if err != nil {
		t.Fatal(err)
	}
	var records map[string]connectKept
	if err := json.Unmarshal(raw, &records); err != nil || records["editor"].Decision != connectDecisionSource || records["editor"].SHA256 != pin {
		t.Fatalf("the Connect record: %s %v", raw, err)
	}
	if open := openKeepQuestions(run); len(open) != 0 {
		t.Fatalf("Connect raised questions: %v", open)
	}
}

// standInForOfficialProgram has the catalogue accept every program as its
// app's official one, for a fixture that stands in for that program.
func standInForOfficialProgram(t *testing.T) {
	saved := catalogueProgramProven
	catalogueProgramProven = func(identity.Code, identity.Proof, string) bool { return true }
	t.Cleanup(func() { catalogueProgramProven = saved })
}

// An unsigned program in a folder the person can write registers itself
// through applications@2 with no Connect click. It holds the name and
// nothing else: every decision about it reads as before the registration,
// it holds no rule on its own entry, and nothing records it as OA's
// integration image.
func TestUnsignedRegistrationHoldsOnlyItsName(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	for _, action := range []string{ActionApplicationRead, ActionApplicationActivate} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	f.a.rights.operators = []string{f.panel.Program}
	d.registeredSelf = f.a.rights.permitOperatorsOnRegistration(nil)
	d.legacyPin = func(context.Context, string) (applicationLegacyPin, error) {
		return applicationLegacyPin{Program: f.comfy.Program, Proof: identity.ProofUnsigned, Image: strings.Repeat("d", 64), ImageSize: 1}, nil
	}
	asked := []struct{ action, resource string }{
		{ActionApplicationManage, "account"},
		{ActionApplicationRegisterSelf, "account"},
		{ActionApplicationRead, "app:editor"},
		{ActionApplicationActivate, "app:editor"},
		{ActionApplicationRead, "app:other"},
		{ActionApplicationActivate, "app:other"},
	}
	decisions := func() []rwire.DecisionOutcome {
		var out []rwire.DecisionOutcome
		for _, a := range asked {
			out = append(out, f.a.rights.decide(ctx, f.comfy, a.action, a.resource).Outcome)
		}
		return out
	}
	before := decisions()
	editor := wire.ApplicationDescriptor{Name: "editor", Program: f.comfy.Program, Title: "Editor", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, editor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if registered, unconfirmed := unconfirmedNow(d, "editor"); !registered || unconfirmed {
		t.Fatal("the unsigned registration is not registered", registered, unconfirmed)
	}
	after := decisions()
	for i, a := range asked {
		if before[i] != after[i] {
			t.Errorf("%s on %s changed from %s to %s", a.action, a.resource, before[i], after[i])
		}
	}
	for _, action := range []string{ActionApplicationRead, ActionApplicationActivate} {
		if read := policy.ReadRule(f.comfy, action, "app:editor"); read.Record != nil {
			t.Errorf("the registering program holds %s on its entry: %+v", action, read.Record)
		}
	}
	if _, err := os.Stat(filepath.Join(d.dir, connectKeptFile)); !os.IsNotExist(err) {
		t.Fatal("the registration recorded an integration image", err)
	}
}
