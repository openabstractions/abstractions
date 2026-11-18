package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// These tests move a kept registration between two copies of one program
// (decisions/RULING-2026-11-28-adopters-declared-only.md, amendment A)
// through the runtime's registry start, its manifest schema and decoder with
// the real rights catalogue, and the person's Book. The signature verdict is
// synthetic: a signed test image cannot be produced here, so each copy is a
// real file whose captured file key the Keep re-holds.
type moveRun struct {
	*selfRegisteredRun
	g *applicationV3Gateway
	// blocked counts message fences after the first Keep.
	blocked int
}

func newMoveRun(t *testing.T) *moveRun {
	t.Helper()
	run := &moveRun{selfRegisteredRun: newSelfRegisteredRun(t), g: starterRegistrationGateway(t)}
	run.attach(t)
	return run
}

func (run *moveRun) attach(t *testing.T) {
	t.Helper()
	if err := run.d.attachApplicationV3(run.ctx, run.g.decoder); err != nil {
		t.Fatal(err)
	}
	run.d.programKeepImage = registry3SyntheticKeepImage
}

func (run *moveRun) restartMove(t *testing.T) {
	t.Helper()
	run.start(t)
	run.attach(t)
}

func moveStarterManifest() *registrationwire.Manifest {
	return starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter"}`))
}

type moveCopy struct {
	signer string
	m      *registrationwire.Manifest
}

// copyAt writes a program file in a fresh folder and returns its
// registration as the native reader would capture it.
func (run *moveRun) copyAt(t *testing.T, c moveCopy) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "sketchpad.exe"))
	if err := os.WriteFile(program, []byte("sketchpad fixture image "+program), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := registrationwire.EncodeManifest(c.m)
	v, digest, err := run.g.decoder(raw, program, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := applicationV3ManifestFile{Raw: raw, Digest: digest, Source: applicationV3Source{Program: program, FileKey: identity.ProgramKey(program)}}
	if c.signer == "" {
		f.Source.Code, f.Source.Proof = identity.Code{Status: "no signature"}, identity.ProofUnsigned
		f.Image, f.ImageSize = strings.Repeat("c", 64), 4096
	} else {
		f.Source.Code, f.Source.Proof = identity.Code{Trusted: true, Status: "valid", Subject: c.signer, Issuer: "Fixture Code Signing CA"}, identity.ProofBound
	}
	if f.Source.FileKey == "" || !f.valid() {
		t.Fatal("fixture copy has no admissible identity", f.Source)
	}
	return v, f
}

func (run *moveRun) entry() (applicationV3Registration, applicationV3ManifestFile, applicationV3Move, bool) {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.v3.entries["sketchpad"], run.d.v3.files["sketchpad"], run.d.moves["sketchpad"], run.d.moves["sketchpad"].serial != 0
}

// keptCopy registers the first copy and keeps it through the person's question.
func (run *moveRun) keptCopy(t *testing.T) (applicationV3Registration, applicationV3ManifestFile) {
	t.Helper()
	v, f := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied || out.Reason != "" {
		t.Fatalf("first registration: %+v", out)
	}
	q := selfRegisteredQuestion(t, run.f, run.d, "sketchpad")
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool { e, _, _, _ := run.entry(); return e.State == "enabled" })
	e, kept, _, _ := run.entry()
	if e.KeepIdentity == "" {
		t.Fatal("the Keep recorded no lineage")
	}
	run.d.messageBlock = func(context.Context, string) error { run.blocked++; return nil }
	return e, kept
}

// Pending questions and their resolution are written by the bound fixture
// worker. Keep the same upper bound for each durable observation.
const moveFixtureObservationBudget = 10 * time.Second

// moveQuestion waits for the pending move question other than skip.
func moveQuestion(t *testing.T, run *moveRun, skip string) asks.Record {
	t.Helper()
	deadline := time.Now().Add(moveFixtureObservationBudget)
	for time.Now().Before(deadline) {
		history, _, err := run.f.a.book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range history {
			if r.Key == asks.ProgramReviewKey && r.Pending() && r.ID != skip {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no move question was asked")
	return asks.Record{}
}

func waitMoveClosed(t *testing.T, run *moveRun) {
	t.Helper()
	deadline := time.Now().Add(moveFixtureObservationBudget)
	for {
		if _, _, _, pending := run.entry(); !pending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the move stayed pending")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A same-signer second copy registers as move_pending while the entry keeps
// serving the first; Keep re-points the entry with its lineage and grants and
// survives a restart.
func TestApplicationV3MoveKeepRepointsTheEntry(t *testing.T) {
	run := newMoveRun(t)
	kept, first := run.keptCopy(t)
	v, second := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	out := run.d.publishApplicationV3(run.ctx, v, second, "self", "")
	if out.Outcome != wire.ApplicationOutcomeApplied || out.Reason != "move_pending" || out.Revision != kept.Revision {
		t.Fatalf("move request: %+v", out)
	}
	q := moveQuestion(t, run, "")
	if e, f, _, _ := run.entry(); e != kept || f.Source.Program != first.Source.Program {
		t.Fatal("the entry stopped serving its kept program before the person answered", e, f.Source.Program)
	}
	view, ok, err := run.d.applicationV3Declaration(run.ctx, "sketchpad")
	if err != nil || !ok || view.Program != first.Source.Program || view.State != "enabled" {
		t.Fatal("the kept program no longer serves", view.Program, view.State, err)
	}
	title, body, details, err := asks.ProgramReviewPresentation(q.Content.Slots)
	if err != nil || title != "Use Sketchpad from "+filepath.Dir(second.Source.Program)+"?" || body != q.Text ||
		body != "Use it only if you installed this copy yourself." || details != "Program: "+second.Source.Program {
		t.Fatalf("question words: %q %q %q %v", title, body, details, err)
	}
	if len(q.Options) != 2 || q.Options[0] != "keep" || q.Options[1] != "not_now" {
		t.Fatal("question options", q.Options)
	}
	if run.f.answerable(run.f.me(), q, "keep") {
		t.Fatal("an assistant may answer the move question")
	}
	// The same request again keeps the one question.
	if again := run.d.publishApplicationV3(run.ctx, v, second, "self", ""); again.Reason != "move_pending" {
		t.Fatalf("repeated move request: %+v", again)
	}
	// The old program holds its own Allow to announce as the app; after Keep
	// the entry's program alone decides who acts as app:sketchpad.
	oldCaller := rights.Subject{Account: run.d.owner, Program: first.Source.Program}
	presence := wire.ApplicationPresence{Application: "sketchpad", LeaseMs: 30000}
	policy := run.f.a.rights.policy
	if err := policy.RegisterAction(ActionApplicationAnnounce); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(oldCaller, ActionApplicationAnnounce, "app:sketchpad", true); err != nil {
		t.Fatal(err)
	}
	if got := run.d.announce(run.ctx, oldCaller, presence); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the kept program cannot act as the app while the move waits: %+v", got)
	}
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool { _, f, _, _ := run.entry(); return f.Source.Program == second.Source.Program })
	e, f, _, pending := run.entry()
	if pending || e.State != "enabled" || e.Source != "self" || e.Revision == kept.Revision || e.KeepIdentity != kept.KeepIdentity {
		t.Fatalf("Keep did not carry the kept state: %+v", e)
	}
	if f.Source.Code != second.Source.Code || f.Digest != second.Digest {
		t.Fatal("the entry does not hold the kept copy's documents")
	}
	if run.blocked != 0 {
		t.Fatal("the move fenced the app's message grants")
	}
	if got := run.d.announce(run.ctx, oldCaller, presence); got.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatalf("the old program still acts as the app after Keep: %+v", got)
	}
	if _, err := os.Stat(run.d.v3.filePath(kept.FileRevision)); !os.IsNotExist(err) {
		t.Fatal("the first copy's record stayed", err)
	}
	run.restartMove(t)
	if e2, f2, _, _ := run.entry(); e2.Revision != e.Revision || f2.Source.Program != second.Source.Program || e2.KeepIdentity != kept.KeepIdentity {
		t.Fatal("the move did not survive a restart", e2, f2.Source.Program)
	}
}

// Not now changes nothing, and a later request replaces a pending one and
// retires its question.
func TestApplicationV3MoveNotNowAndReplacement(t *testing.T) {
	run := newMoveRun(t)
	kept, first := run.keptCopy(t)
	v, second := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, v, second, "self", ""); out.Reason != "move_pending" {
		t.Fatalf("move request: %+v", out)
	}
	q := moveQuestion(t, run, "")
	answer(t, run.f, q.ID, "not_now")
	waitMoveClosed(t, run)
	if e, f, _, _ := run.entry(); e != kept || f.Source.Program != first.Source.Program {
		t.Fatal("Not now changed the registration")
	}
	// Within the hour after Not now, the same copy's request still reads
	// move_pending and asks nothing.
	for _, expected := range []string{"", kept.Revision} {
		if out := run.d.publishApplicationV3(run.ctx, v, second, "self", expected); out.Outcome != wire.ApplicationOutcomeApplied || out.Reason != "move_pending" {
			t.Fatalf("declined copy's request, expected %q: %+v", expected, out)
		}
	}
	if _, _, _, pending := run.entry(); pending {
		t.Fatal("a declined copy's request is pending again")
	}
	history, _, err := run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range history {
		if r.Key == asks.ProgramReviewKey && r.Pending() {
			t.Fatal("a declined copy's request asked a second question")
		}
	}
	// Another copy asks, and a later one replaces it before the person answers.
	vb, other := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, vb, other, "self", kept.Revision); out.Reason != "move_pending" {
		t.Fatalf("move request with the entry revision: %+v", out)
	}
	replaced := moveQuestion(t, run, "")
	v3, third := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, v3, third, "self", ""); out.Reason != "move_pending" {
		t.Fatalf("later move request: %+v", out)
	}
	latest := moveQuestion(t, run, replaced.ID)
	if _, _, details, err := asks.ProgramReviewPresentation(latest.Content.Slots); err != nil || details != "Program: "+third.Source.Program {
		t.Fatal("the later question does not name the later copy", details, err)
	}
	deadline := time.Now().Add(moveFixtureObservationBudget)
	for {
		r, found, err := run.f.a.book.ApplicationRecord(replaced.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !found || !r.Pending() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replaced question stayed pending")
		}
		time.Sleep(10 * time.Millisecond)
	}
	answer(t, run.f, latest.ID, "keep")
	waitDirectory(t, run.d, func() bool { _, f, _, _ := run.entry(); return f.Source.Program == third.Source.Program })
}

// Every copy the ruling refuses reads forbidden "program" and leaves the
// kept entry and the person's questions as they were.
func TestApplicationV3MoveRefusals(t *testing.T) {
	retitled := moveStarterManifest()
	retitled.Title = "Sketchpad Pro"
	dropped := starterManifest()
	for name, c := range map[string]moveCopy{
		"unsigned":     {m: moveStarterManifest()},
		"other signer": {signer: "Someone Else", m: moveStarterManifest()},
		"title":        {signer: "Example Software", m: retitled},
		"starter-only": {signer: "Example Software", m: dropped},
	} {
		t.Run(name, func(t *testing.T) {
			run := newMoveRun(t)
			kept, first := run.keptCopy(t)
			v, other := run.copyAt(t, c)
			for _, expected := range []string{"", kept.Revision} {
				out := run.d.publishApplicationV3(run.ctx, v, other, "self", expected)
				if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "program" {
					t.Fatalf("expected %q: %+v", expected, out)
				}
			}
			if e, f, _, pending := run.entry(); e != kept || f.Source.Program != first.Source.Program || pending {
				t.Fatal("a refused copy changed the registration")
			}
			history, _, err := run.f.a.book.ApplicationHistory()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range history {
				if r.Key == asks.ProgramReviewKey {
					t.Fatal("a refused copy asked the person")
				}
			}
		})
	}
}

// A lower declaration version never moves. Only applications@3 and appmodel@1
// decode today, so the comparison is read on encoded manifests directly.
func TestApplicationV3MoveVersionNotLower(t *testing.T) {
	encode := func(version, offers string) []byte {
		m := moveStarterManifest()
		m.Version, m.Offers.Version = version, offers
		return registrationwire.EncodeManifest(m)
	}
	current := encode("applications@3", "appmodel@1")
	for name, tc := range map[string]struct {
		kept, next []byte
		want       bool
	}{
		"equal":                {current, current, true},
		"higher":               {current, encode("applications@4", "appmodel@2"), true},
		"lower declaration":    {encode("applications@4", "appmodel@1"), current, false},
		"lower offers":         {encode("applications@3", "appmodel@2"), current, false},
		"unreadable version":   {current, encode("applications@three", "appmodel@1"), false},
		"another family":       {current, encode("descriptor@3", "appmodel@1"), false},
		"undecodable manifest": {current, []byte(`{"name":"sketchpad"}`), false},
	} {
		if got := applicationV3VersionNotLower(tc.kept, tc.next); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	signed := func(raw []byte) applicationV3ManifestFile {
		return applicationV3ManifestFile{Raw: raw, Source: applicationV3Source{Code: identity.Code{Trusted: true, Subject: "Example Software"}, Proof: identity.ProofBound}}
	}
	if !applicationV3MoveAdmissible(signed(current), signed(current), "Sketchpad", "Sketchpad") ||
		applicationV3MoveAdmissible(signed(encode("applications@4", "appmodel@1")), signed(current), "Sketchpad", "Sketchpad") {
		t.Fatal("the move does not read the declaration version")
	}
}

// Another program registering the name of an entry that cannot move reads
// forbidden "program" whatever the entry's source, state or the expected
// revision, so the answer tells the caller nothing about the entry.
func TestApplicationV3MoveOtherEntriesReadProgram(t *testing.T) {
	run := newMoveRun(t)
	v, f := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	pending, _, _, _ := run.entry()
	v2, other := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	for _, expected := range []string{"", pending.Revision, "stale-revision"} {
		if out := run.d.publishApplicationV3(run.ctx, v2, other, "self", expected); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "program" {
			t.Fatalf("pending entry, expected %q: %+v", expected, out)
		}
	}
	operated := moveStarterManifest()
	operated.Name, operated.Title = "operated", "Operated"
	vo, fo := run.copyAt(t, moveCopy{signer: "Example Software", m: operated})
	if out := run.d.publishApplicationV3(run.ctx, vo, fo, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	kept := run.d.v3.entries["operated"].Revision
	vm, fm := run.copyAt(t, moveCopy{signer: "Example Software", m: operated})
	for _, expected := range []string{"", kept} {
		if out := run.d.publishApplicationV3(run.ctx, vm, fm, "self", expected); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "program" {
			t.Fatalf("operator entry, expected %q: %+v", expected, out)
		}
	}
	if _, _, _, asked := run.entry(); asked {
		t.Fatal("a refused registration left a move pending")
	}
}
