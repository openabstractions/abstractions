package main

import (
	"bytes"
	"context"
	"encoding/json"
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
)

// keepQuestion admits a Keep question about name the way a 0.9.0 runtime
// did, for the state a 0.9.1 start migrates.
func keepQuestion(t *testing.T, run *selfRegisteredRun, name, program string) string {
	t.Helper()
	key, err := selfRegisteredRequestKey()
	if err != nil {
		t.Fatal(err)
	}
	record, outcome, err := run.f.a.book.AskApplicationFrom(run.f.a.scope, run.f.a.display, key, asks.ConnectKey,
		map[string]string{"program": program, "title": name, "name": name, "requests": "", "purposes": ""}, listen.Seen{Why: "0.9.0 fixture"}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		t.Fatalf("admitting the question: %s %v", outcome, err)
	}
	asEarlierQuestion(t, run.f.bookPath, record, name)
	return record.ID
}

// asEarlierQuestion rewrites the waiting self-registration question record
// in the Book at path to the form 0.9.0 wrote: its key, its options Keep and
// Remove, its text, and its two slots program and title, as the published
// 0.9.0 Book holds them.
func asEarlierQuestion(t *testing.T, path string, record asks.Record, title string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(raw, []byte(`"id":"`+record.ID+`"`))
	if start < 0 {
		t.Fatal("the Book does not hold the question")
	}
	end := len(raw)
	if next := bytes.Index(raw[start+1:], []byte(`"id":"`)); next >= 0 {
		end = start + 1 + next
	}
	text, _ := json.Marshal(record.Text)
	old, _ := json.Marshal("Let " + title + " work with OpenAbstractions?")
	if record.Content == nil {
		t.Fatal("the question holds no slots")
	}
	slots, _ := json.Marshal(record.Content.Slots)
	earlierSlots, _ := json.Marshal(map[string]string{"program": record.Content.Slots["program"], "title": record.Content.Slots["title"]})
	span := raw[start:end]
	for _, edit := range [][2]string{
		{`"key":"` + asks.ConnectKey + `"`, `"key":"` + asks.SelfRegisteredKey + `"`},
		{`"text":` + string(text), `"text":` + string(old)},
		{`"options":["keep","not_now"]`, `"options":["keep","remove"]`},
		{`"Slots":` + string(slots), `"Slots":` + string(earlierSlots)},
	} {
		if !bytes.Contains(span, []byte(edit[0])) {
			t.Fatalf("the question lacks %s", edit[0])
		}
		span = bytes.Replace(span, []byte(edit[0]), []byte(edit[1]), 1)
	}
	raw = append(append(append([]byte{}, raw[:start]...), span...), raw[end:]...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// openKeepQuestions lists the open self-registration questions.
func openKeepQuestions(run *selfRegisteredRun) []string {
	var ids []string
	for _, r := range run.f.a.book.List(true) {
		if asks.IsSelfRegistered(r.Key) {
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
	if !d.matchConnect(ctx, "editor", revision, program, pin, d.v3.files["editor"].Source.FileKey, "") {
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
	d.registeredSelf = f.a.rights.permitOperatorsOnRegistration(t.Context(), nil)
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
