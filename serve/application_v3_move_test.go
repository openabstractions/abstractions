package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// These tests register copies of one program through the runtime's registry
// start, its manifest schema and decoder with the real rights catalogue, and
// the person's Book. The signature verdict is synthetic: a signed test image
// cannot be produced here, so each copy is a real file with its captured
// file key.
type moveRun struct {
	*selfRegisteredRun
	g *applicationV3Gateway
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

func (run *moveRun) entry() (applicationV3Registration, applicationV3ManifestFile) {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.v3.entries["sketchpad"], run.d.v3.files["sketchpad"]
}

// keptCopy registers the first copy.
func (run *moveRun) keptCopy(t *testing.T) (applicationV3Registration, applicationV3ManifestFile) {
	t.Helper()
	v, f := run.copyAt(t, moveCopy{signer: "Example Software", m: moveStarterManifest()})
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied || out.Reason != "" {
		t.Fatalf("first registration: %+v", out)
	}
	e, kept := run.entry()
	return e, kept
}

// Moves are off until the install-root check and Undo are built: every copy from another program reads conflict
// "program", a same-publisher copy included, whatever the entry's source or
// the expected revision. The entry stays as it was, and nobody is asked.
func TestApplicationV3AnotherProgramReadsConflict(t *testing.T) {
	retitled := moveStarterManifest()
	retitled.Title = "Sketchpad Pro"
	for name, c := range map[string]moveCopy{
		"same publisher": {signer: "Example Software", m: moveStarterManifest()},
		"unsigned":       {m: moveStarterManifest()},
		"other signer":   {signer: "Someone Else", m: moveStarterManifest()},
		"title":          {signer: "Example Software", m: retitled},
	} {
		t.Run(name, func(t *testing.T) {
			run := newMoveRun(t)
			kept, first := run.keptCopy(t)
			v, other := run.copyAt(t, c)
			for _, expected := range []string{"", kept.Revision} {
				out := run.d.publishApplicationV3(run.ctx, v, other, "self", expected)
				if out.Outcome != wire.ApplicationOutcomeConflict || out.Reason != "program" {
					t.Fatalf("expected %q: %+v", expected, out)
				}
			}
			if e, f := run.entry(); e != kept || f.Source.Program != first.Source.Program {
				t.Fatal("another program changed the registration")
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Fatal("another program's registration asked the person", open[0].Key)
			}
		})
	}
	run := newMoveRun(t)
	operated := moveStarterManifest()
	operated.Name, operated.Title = "operated", "Operated"
	vo, fo := run.copyAt(t, moveCopy{signer: "Example Software", m: operated})
	if out := run.d.publishApplicationV3(run.ctx, vo, fo, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	revision := run.d.v3.entries["operated"].Revision
	vm, fm := run.copyAt(t, moveCopy{signer: "Example Software", m: operated})
	for _, expected := range []string{"", revision} {
		if out := run.d.publishApplicationV3(run.ctx, vm, fm, "self", expected); out.Outcome != wire.ApplicationOutcomeConflict || out.Reason != "program" {
			t.Fatalf("operator entry, expected %q: %+v", expected, out)
		}
	}
}
