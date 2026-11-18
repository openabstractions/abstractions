//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// These tests register real unsigned PE files through the production
// applications@3 decoder: the manifest resource is an applications@3
// manifest, and the image carries no signature.
func unsignedTestDecoder(raw []byte, program string, held *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
	return (&applicationV3Gateway{}).decoder(raw, program, held)
}

type unsignedRun struct {
	*selfRegisteredRun
	program string
	subject rwire.Subject
	// name is the registered name; empty is comfyui.
	name string
}

func (run *unsignedRun) application() string {
	if run.name == "" {
		return "comfyui"
	}
	return run.name
}

func newUnsignedRun(t *testing.T, title string) *unsignedRun {
	t.Helper()
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "comfy-helper.exe")
	writeUnsignedImage(t, program, title, false)
	return &unsignedRun{selfRegisteredRun: run, program: program,
		subject: rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}}
}

func writeUnsignedImage(t *testing.T, program, title string, variant bool) {
	t.Helper()
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "comfyui", Title: title,
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	if err := os.WriteFile(program, manifestPE(raw, variant), 0o600); err != nil {
		t.Fatal(err)
	}
}

func imagePin(t *testing.T, program string) (string, int64) {
	t.Helper()
	b, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), int64(len(b))
}

func (run *unsignedRun) entry() (applicationV3Registration, applicationV3ManifestFile, bool) {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	e, ok := run.d.v3.entries[run.application()]
	return e, run.d.v3.files[run.application()], ok
}

func (run *unsignedRun) register(t *testing.T) applicationV3Registration {
	t.Helper()
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("unsigned self-registration: %+v", out)
	}
	e, f, ok := run.entry()
	if !ok || e.State != "enabled" || f.Source.signed() {
		t.Fatalf("unsigned registration is not registered and unsigned: %+v %+v", e, f.Source)
	}
	image, size := imagePin(t, run.program)
	if f.Image != image || f.ImageSize != size {
		t.Fatal("the registration does not pin the held image", f.Image, f.ImageSize)
	}
	return e
}

// keep writes the Keep a 0.9.0 runtime recorded when the person answered
// its question: the state a 0.9.1 installer re-pin migrates. A 0.9.1
// registration waits for nothing.
func (run *unsignedRun) keep(t *testing.T) applicationV3Registration {
	t.Helper()
	name := run.application()
	if !run.d.lock(run.ctx) {
		t.Fatal(run.ctx.Err())
	}
	defer run.d.unlock()
	var kept applicationV3Registration
	err := run.d.withRegistrationStorageLocked(run.ctx, func(map[string]wire.ApplicationDescriptor) error {
		next := maps.Clone(run.d.v3.entries)
		e := next[name]
		e.OwnKeep = ownRegistrationKeep{Question: "0.9.0-keep", RequestedRevision: e.Revision, CommittedRevision: e.Revision}
		next[name], kept = e, e
		return run.d.v3.persistLocked(run.ctx, next)
	})
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func TestUnsignedManifestReaderReturnsItsPin(t *testing.T) {
	program := filepath.Join(t.TempDir(), "unsigned.exe")
	if err := os.WriteFile(program, manifestPE([]byte("{}"), false), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := oasetup.OpenSignedApplicationManifest(context.Background(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	image, size := imagePin(t, program)
	if h.Signed || h.Pinned || h.ImageSHA256 != image || h.ImageSize != size || string(h.Bytes) != "{}" {
		t.Fatalf("unsigned read: signed=%t pinned=%t %s %d", h.Signed, h.Pinned, h.ImageSHA256, h.ImageSize)
	}
	if err := h.OwnedImage().Admit(context.Background()); err == nil {
		t.Fatal("an unpinned unsigned image was admitted as an own host")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(program, program+".moved"); err != nil {
		t.Fatal("the reader retained the file", err)
	}
}

func TestAppCommandStricterNeverLooser(t *testing.T) {
	run := newSelfRegisteredRun(t)
	gateway := starterRegistrationGateway(t)
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	m := starterManifest(starterRequest("abstraction.facade/command.destroy", `{"command":"models.delete"}`))
	m.Offers.Commands = append(m.Offers.Commands, appmodel.DeclaredCommand{Name: "models.delete", Class: appmodel.CommandClassDestroy})
	program := filepath.Join(t.TempDir(), "command-owner.exe")
	subject := rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}
	write := func() {
		t.Helper()
		if err := os.WriteFile(program, manifestPE(registration.EncodeManifest(m), false), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if result := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); result.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(result)
	}
	m.Requests[0].Action = "abstraction.facade/command.read"
	write()
	if result := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); result.Outcome != wire.ApplicationOutcomeInvalid || result.Reason != "manifest:request:looser" {
		t.Fatal(result)
	}
}

// An unsigned program registers at once with the image the platform proved,
// and no question is asked. A rebuilt image at the same path does not start
// until its own Register re-pins the name with one Activity line; a copy at
// another path reads conflict.
func TestUnsignedRegisterPinsWithoutReview(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	var activity []string
	run.d.activity = func(event, _ string, attrs map[string]string) { activity = append(activity, event+" "+attrs["app"]) }
	registered := run.register(t)
	held, err := run.d.revalidateApplicationV3(run.ctx, fileid.Self, "comfyui", registered.Revision)
	if err != nil {
		t.Fatal("the registered unsigned program was refused", err)
	}
	if !held.Pinned || held.Signed {
		t.Fatal("the image was not admitted by its pin")
	}
	if err := held.OwnedImage().Admit(run.ctx); err != nil {
		t.Fatal("the pinned image cannot start as its own host", err)
	}
	held.Close()
	run.noQuestion(t)

	writeUnsignedImage(t, run.program, "ComfyUI", true)
	if _, err := run.d.revalidateApplicationV3(run.ctx, fileid.Self, "comfyui", registered.Revision); !errors.Is(err, errApplicationV3ImageChanged) {
		t.Fatal("a rebuilt image started before its Register", err)
	}
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the rebuilt image's Register:", out)
	}
	e, f, _ := run.entry()
	image, size := imagePin(t, run.program)
	if e.State != "enabled" || f.Image != image || f.ImageSize != size {
		t.Fatalf("the rebuilt image was not pinned: %+v", e)
	}
	if len(activity) != 1 || activity[0] != "application.repinned comfyui" {
		t.Fatal("the re-pin wrote no single Activity line", activity)
	}
	held, err = run.d.revalidateApplicationV3(run.ctx, fileid.Self, "comfyui", e.Revision)
	if err != nil {
		t.Fatal("the re-pinned image was refused", err)
	}
	held.Close()
	run.noQuestion(t)

	other := filepath.Join(t.TempDir(), "comfy-helper.exe")
	writeUnsignedImage(t, other, "ComfyUI", false)
	otherSubject := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(other)}
	if out := run.d.registerApplicationV3(run.ctx, otherSubject, fileid.Self, other, ""); out.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatal("a copy at another path:", out)
	}
	if e2, f2, _ := run.entry(); e2 != e || f2.Source.Program != f.Source.Program {
		t.Fatal("the copy at another path changed the entry")
	}
	run.noQuestion(t)
}

func TestApplicationObserveOwnReadsTheRegistrationWithoutReadGrant(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	change := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if change.Outcome != wire.ApplicationOutcomeApplied || change.Reason != "" || change.Revision == "" {
		t.Fatalf("register: %+v", change)
	}
	gateway := &applicationV3Gateway{directory: run.d, epoch: "fixture-epoch"}
	caller := applicationV3Caller{subject: run.subject, peer: &identity.Peer{}, recheck: func() error { return nil }}
	ordinary := gateway.observe(run.ctx, caller, applications.Query{Application: "comfyui", Limit: 2})
	if len(ordinary.Registrations) != 0 {
		t.Fatalf("the app read the operator directory: %+v", ordinary)
	}
	key := identity.ProgramKey(run.program)
	read := func(state applications.OwnRegistrationState, revision string) applications.OwnRegistration {
		t.Helper()
		held, err := openOwnRegistrationImage(run.ctx, fileid.Self, run.program)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		rows, err := run.d.ownRegistrationRows(run.ctx, held)
		if err != nil || len(rows) != 1 {
			t.Fatalf("read own registration: %+v %v", rows, err)
		}
		row := rows[0]
		if row.State != state || row.Revision != revision || row.Name != "comfyui" {
			t.Fatalf("own registration: %+v, want state %v revision %s", row, state, revision)
		}
		return row
	}
	// A registration is registered at once and carries no Keep receipt.
	kept := read(applications.OwnRegistrationStateKept, change.Revision)
	if kept.Keep != nil {
		t.Fatalf("a registration carried a Keep receipt: %+v", kept.Keep)
	}
	enable := false
	disabled := run.d.changeProgramFacet(run.ctx, kept.Revision, registration.FacetReference{Kind: registration.FacetKindApplication, Name: "comfyui"}, &enable)
	if disabled.Outcome != registration.OutcomeApplied {
		t.Fatalf("disable: %+v", disabled)
	}
	if row := read(applications.OwnRegistrationStateDisabled, disabled.Revision); row.Keep != nil {
		t.Fatalf("disabled revision carried a Keep: %+v", row)
	}
	writeUnsignedImage(t, run.program, "ComfyUI", true)
	if identity.ProgramKey(run.program) != key {
		t.Fatal("the in-place rewrite unexpectedly changed its file key")
	}
	held, err := openOwnRegistrationImage(run.ctx, fileid.Self, run.program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	foreign, err := run.d.ownRegistrationRows(run.ctx, held)
	if err != nil || len(foreign) != 0 {
		t.Fatalf("a replacement image obtained the receipt: %+v %v", foreign, err)
	}
}

func TestApplicationObserveOwnUsesBoundNativeCaller(t *testing.T) {
	peer, recheck := applicationV3NativePeer(t)
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := openTestApplications(t.TempDir(), subject.Account,
		func(context.Context, rwire.Subject, string, string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := d.attachApplicationV3(ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	program := identity.NormalizeSubjectProgram(subject.Program)
	v, f := registration1459File(t, "comfyui", program, "ComfyUI")
	f.Source.FileKey = identity.ProgramKey(program)
	f.Source.Code = identity.Code{}
	f.Source.Proof = identity.ProofUnsigned
	f.Image, f.ImageSize = imagePin(t, program)
	change := d.publishApplicationV3(ctx, v, f, "self", "")
	if change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("fixture entry: %+v", change)
	}
	foreign, foreignFile := registration1459File(t, "unrelated", registration1459Program("unrelated.exe"), "Unrelated")
	if out := d.publishApplicationV3(ctx, foreign, foreignFile, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	gateway := &applicationV3Gateway{directory: d, epoch: d.epoch}
	caller := applicationV3Caller{subject: rwire.Subject{Account: subject.Account, Program: program}, peer: peer, recheck: recheck}
	first := gateway.observeOwn(ctx, caller, "", 0)
	if first.Outcome != applications.OutcomePage || first.Cursor == "" || len(first.Registrations) != 1 ||
		first.Registrations[0].Name != "comfyui" || first.Registrations[0].State != applications.OwnRegistrationStateKept {
		t.Fatalf("caller-scoped snapshot: %+v", first)
	}
	retitled, refile := registration1459File(t, "comfyui", program, "ComfyUI renamed")
	refile.Source, refile.Image, refile.ImageSize = f.Source, f.Image, f.ImageSize
	if again := d.publishApplicationV3(ctx, retitled, refile, "self", ""); again.Outcome != wire.ApplicationOutcomeApplied || again.Revision == change.Revision {
		t.Fatalf("own republish: %+v", again)
	}
	if stale := gateway.observeOwn(ctx, caller, first.Cursor, 0); stale.Outcome != applications.OutcomeStale || len(stale.Registrations) != 0 {
		t.Fatalf("old cursor: %+v", stale)
	}
	page := gateway.observeOwn(ctx, caller, "", 0)
	if page.Outcome != applications.OutcomePage || len(page.Registrations) != 1 || page.Registrations[0].State != applications.OwnRegistrationStateKept ||
		page.Registrations[0].Revision == change.Revision {
		t.Fatalf("caller-scoped snapshot after the republish: %+v", page)
	}
	caller.subject.Program = foreign.Program
	if denied := gateway.observeOwn(ctx, caller, "", 0); denied.Outcome != applications.OutcomeForbidden || len(denied.Registrations) != 0 {
		t.Fatalf("foreign caller path: %+v", denied)
	}
}

// noQuestion fails when the Book holds an open question.
func (run *unsignedRun) noQuestion(t *testing.T) {
	t.Helper()
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("the Book holds %d open questions: %+v", len(open), open[0])
	}
}

func (run *unsignedRun) restart(t *testing.T) {
	t.Helper()
	run.start(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
}

func TestUnsignedManifestReaderReleasesTheFileOnError(t *testing.T) {
	program := filepath.Join(t.TempDir(), "unsigned.bin")
	if err := os.WriteFile(program, []byte("not a program image"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := oasetup.OpenSignedApplicationManifest(context.Background(), fileid.Self, program)
	if err == nil || h != nil {
		if h != nil {
			h.Close()
		}
		t.Fatal("an unsigned file without a declaration was read")
	}
	if err := os.Rename(program, program+".moved"); err != nil {
		t.Fatal("the failed reader retained the file", err)
	}
}

func TestUnsignedProgramCannotTakeAReservedTitle(t *testing.T) {
	run := newUnsignedRun(t, "OpenAbstractions Helper")
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("an unsigned program took a reserved title", out)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a refused registration was stored")
	}
}

// Setup re-pins, as the installing operator, the entry of an unsigned app it
// updated (architect ruling 2026-11-10). The person kept the earlier version
// at cu\0.8.0-r17; the update installs cu\0.8.0-r22. Setup's Register names
// the entry's revision and the new program: the entry keeps its source and
// Keep, takes the new path and image pin, and the app's own republish of that
// image then updates it silently. A stale revision, a pending entry and an
// operator's unsigned registration without a revision change nothing; an
// image other than the pinned one at the new path meets conflict "identity".
func TestSetupRepinsAnUnsignedUpdateAndTheAppRepublishesSilently(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	run.d.operator = func(program string) bool { return identity.SameSubjectProgram(program, run.f.panel.Program) }
	run.register(t)
	kept := run.keep(t)
	updated := filepath.Join(filepath.Dir(filepath.Dir(run.program)), "0.8.0-r22", "launch-helper.exe")
	if err := os.MkdirAll(filepath.Dir(updated), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, updated, "ComfyUI", true)

	if out := run.d.registerApplicationV3(run.ctx, run.f.panel, fileid.Self, updated, ""); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "unsigned_source" {
		t.Fatal("an operator registered an unsigned image without the entry's revision:", out)
	}
	if out := run.d.registerApplicationV3(run.ctx, run.f.panel, fileid.Self, updated, "stale"+kept.Revision[5:]); out.Outcome != wire.ApplicationOutcomeConflict || out.Reason != "revision" {
		t.Fatal("a stale re-pin:", out)
	}
	// The person kept the app by its title: an image declaring another
	// title is no continuation, and the Keep never carries over to it.
	retitled := filepath.Join(filepath.Dir(updated), "retitled-helper.exe")
	writeUnsignedImage(t, retitled, "ComfyUI Renamed", true)
	if out := run.d.registerApplicationV3(run.ctx, run.f.panel, fileid.Self, retitled, kept.Revision); out.Outcome != wire.ApplicationOutcomeConflict || out.Reason != "identity" {
		t.Fatal("a re-pin to another title:", out)
	}
	if e, f, _ := run.entry(); e != kept || !identity.SameSubjectProgram(f.Source.Program, run.program) {
		t.Fatal("a refused re-pin changed the entry", e, f.Source.Program)
	}

	out := run.d.registerApplicationV3(run.ctx, run.f.panel, fileid.Self, updated, kept.Revision)
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("Setup's re-pin:", out)
	}
	repinned, f, _ := run.entry()
	image, size := imagePin(t, updated)
	if repinned.Source != "self" || repinned.State != "enabled" || !identity.SameSubjectProgram(f.Source.Program, updated) || f.Image != image || f.ImageSize != size {
		t.Fatalf("the re-pin did not keep the entry with the new pin: %+v %s", repinned, f.Source.Program)
	}

	// The app's own republish from the new path carries the pin: silent.
	self := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(updated)}
	if out := run.d.registerApplicationV3(run.ctx, self, fileid.Self, updated, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the app's republish after the re-pin:", out)
	}
	if e, _, _ := run.entry(); e.State != "enabled" || e.Source != "self" {
		t.Fatal("the republish asked again", e)
	}
	run.noQuestion(t)
	held, err := run.d.revalidateApplicationV3(run.ctx, fileid.Self, "comfyui", func() string { e, _, _ := run.entry(); return e.Revision }())
	if err != nil {
		t.Fatal("the re-pinned image cannot start", err)
	}
	held.Close()

	// Another image at the re-pinned path re-pins the name.
	writeUnsignedImage(t, updated, "ComfyUI", false)
	if out := run.d.registerApplicationV3(run.ctx, self, fileid.Self, updated, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("a rebuilt image at the re-pinned path:", out)
	}
	if _, f, _ := run.entry(); f.Image != func() string { i, _ := imagePin(t, updated); return i }() {
		t.Fatal("the rebuilt image was not pinned")
	}
}
