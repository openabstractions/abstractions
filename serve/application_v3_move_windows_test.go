//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// moveFixtureVerdict is the signature verdict of the fixture copies: the
// signer moveRun.copyAt records for the kept copy.
var moveFixtureVerdict = identity.Code{Trusted: true, Status: "valid", Subject: "Example Software", Issuer: "Fixture Code Signing CA"}

// realCopy writes a PE image carrying the manifest and captures it through
// the native reader, as registration does. Only the signature verdict is
// synthetic; the hold is released before it returns.
func (run *moveRun) realCopy(t *testing.T, m *registrationwire.Manifest) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	program := filepath.Join(t.TempDir(), "sketchpad.exe")
	if err := os.WriteFile(program, manifestPE(registrationwire.EncodeManifest(m), false), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := openSignedApplicationManifest(run.ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	path := identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))
	v, digest, err := run.g.decoder(held.Bytes, path, held)
	if err != nil {
		t.Fatal(err)
	}
	return v, applicationV3ManifestFile{Raw: bytes.Clone(held.Bytes), Panel: bytes.Clone(held.Panel), Digest: digest,
		Source: applicationV3Source{Program: path, FileKey: applicationV3HeldKey(held), Code: moveFixtureVerdict, Proof: identity.ProofBound}}
}

// Keep reopens the moved program with the native reader: an unchanged copy
// moves, and a copy rewritten between the question and the answer is refused
// with the entry unchanged and the move cleared.
func TestApplicationV3MoveKeepRereadsTheImage(t *testing.T) {
	for name, rewrite := range map[string]bool{"unchanged": false, "rewritten": true} {
		t.Run(name, func(t *testing.T) {
			run := newMoveRun(t)
			kept, first := run.keptCopy(t)
			run.d.programKeepImage = nil
			run.d.moveVerdict = func(h *heldApplicationManifest) { h.Code, h.Proof = moveFixtureVerdict, identity.ProofBound }
			v, second := run.realCopy(t, moveStarterManifest())
			if out := run.d.publishApplicationV3(run.ctx, v, second, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied || out.Reason != "move_pending" {
				t.Fatalf("move request: %+v", out)
			}
			q := moveQuestion(t, run, "")
			readMove := func() []applications.OwnRegistration {
				t.Helper()
				held, err := openSignedApplicationManifest(run.ctx, fileid.Self, second.Source.Program)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				run.d.moveVerdict(held)
				rows, err := run.d.ownRegistrationRows(run.ctx, held)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			if rows := readMove(); len(rows) != 1 || rows[0].State != applications.OwnRegistrationStatePending ||
				rows[0].Revision != kept.Revision || rows[0].Keep != nil {
				t.Fatalf("pending copy observation: %+v", rows)
			}
			if rewrite {
				changed := moveStarterManifest()
				changed.Description = "Another build at the same path."
				if err := os.WriteFile(second.Source.Program, manifestPE(registrationwire.EncodeManifest(changed), false), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := recaptureApplicationV3Move(run.ctx, second, run.d.moveVerdict); !errors.Is(err, errApplicationV3MoveChanged) {
					t.Fatal("the rewritten copy was not refused", err)
				}
			}
			answer(t, run.f, q.ID, "keep")
			if !rewrite {
				waitDirectory(t, run.d, func() bool { _, f, _, _ := run.entry(); return f.Source.Program == second.Source.Program })
				if e, _, _, pending := run.entry(); pending || e.State != "enabled" || e.KeepIdentity != kept.KeepIdentity {
					t.Fatalf("Keep of the unchanged copy: %+v", e)
				}
				rows := readMove()
				if len(rows) != 1 || rows[0].State != applications.OwnRegistrationStateKept || rows[0].Keep == nil ||
					rows[0].Keep.Question != q.ID || rows[0].Keep.RequestedRevision != kept.Revision ||
					rows[0].Keep.CommittedRevision != rows[0].Revision || rows[0].Revision == kept.Revision {
					t.Fatalf("committed moved copy observation: %+v", rows)
				}
				return
			}
			waitMoveClosed(t, run)
			if e, f, _, _ := run.entry(); e != kept || f.Source.Program != first.Source.Program {
				t.Fatal("Keep of a rewritten copy changed the registration")
			}
			if rows := readMove(); len(rows) != 0 {
				t.Fatalf("rewritten copy received a registration or Keep: %+v", rows)
			}
		})
	}
}
