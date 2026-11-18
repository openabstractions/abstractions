//go:build oa_identitytest && windows

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// The trust anchor supplies only the signer verdict for the disposable
// images. The relocation uses the real held paths, digest and registry CAS.
func TestInstallMoveRepairsSignedRegistrations(t *testing.T) {
	testInstallMoveRepairsDeclarationsAndRegistrations(t, func(t *testing.T, record string) {
		t.Helper()
		images, err := parseShippedProviderImages(record)
		if err != nil {
			t.Fatal(err)
		}
		publisher := identity.Code{Subject: "OA Test Publisher", Issuer: "OA Test Issuer", Organization: "OA Test Publisher", CommonName: "OA Test Publisher"}
		signers := make(map[string]identity.Code, len(images))
		for _, digest := range images {
			signers[digest] = publisher
		}
		identity.IdentityTestTrust(t, signers)
	})
}

// The installer changes the file identity and publishes a matching digest.
// Only the signer verdict is supplied by the test trust anchor. Each upgrade
// uses the native open, digest, containment and recheck before its registry CAS.
func TestOAUpgradeCarriesTheKeptAndWaitingProviderAcross(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "registry", true: "legacy-declaration"}[legacy], func(t *testing.T) {
			r, run, caller, program := registry3UnsignedPersonFixture(t)
			data, err := os.ReadFile(program)
			if err != nil {
				t.Fatal(err)
			}
			old := append(slices.Clone(data), 1)
			replacement := append(slices.Clone(data), 2)
			runtimeBytes := append(data, 3)
			runtime := filepath.Join(filepath.Dir(program), "openabstractions.exe")
			for path, image := range map[string][]byte{runtime: runtimeBytes, program: old} {
				if err := os.WriteFile(path, image, 0700); err != nil {
					t.Fatal(err)
				}
			}
			publisher := identity.Code{Subject: "OA Test Publisher", Issuer: "OA Test Issuer", Organization: "OA Test Publisher", CommonName: "OA Test Publisher"}
			digest := fmt.Sprintf("%x", sha256.Sum256(replacement))
			identity.IdentityTestTrust(t, map[string]identity.Code{
				fmt.Sprintf("%x", sha256.Sum256(old)):          publisher,
				fmt.Sprintf("%x", sha256.Sum256(runtimeBytes)): publisher,
				digest: publisher,
			})
			spec := registry3Candidate(t, "unsigned").Spec
			spec.Program = program
			// A registration call carries its caller's deadline; without one
			// the provider.manage decision has only its 500 ms fallback.
			call, cancel := testWaitContext(t, run.ctx)
			defer cancel()
			if out := r.registerProgram(call, caller, "", true, spec, fileid.Self); out.Outcome != registration.OutcomeApplied {
				t.Fatal("signed registration", out)
			}
			rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
			if err != nil || len(rows) != 1 || rows[0].Verification != registration.VerificationVerified {
				t.Fatal("registered signed image", rows, err)
			}
			key := rows[0].Key
			keepAndRedeclareWithVideo(t, r, run, caller, rows[0])
			first := programKeepQuestion(t, run, key)
			before, oldImage, _, ok := run.d.programSelfEntry(key)
			if !ok || !keptServes(t, run) {
				t.Fatal("initial kept provider and waiting change", before, oldImage, ok)
			}
			if legacy {
				file := registry3LegacyFile("unsigned", program)
				file.Declaration.Models = []string{"chat:installed-declaration"}
				registry3WriteLegacy(t, r.providers.dir, file)
			}
			if err := os.Rename(program, program+".previous"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(program, replacement, 0700); err != nil {
				t.Fatal(err)
			}
			group := &shippedProgramReview{report: func(err error) { t.Log(err) }}
			group.attach(run.k)
			r.providers.shippedImagesUnresolved = group.snapshot
			pin := shippedTestRecord(map[string]string{filepath.Base(program): digest})
			r.providers.observeShippedImage = func(ctx context.Context, p string, prior *applicationV3Source) (registration.Verification, *applicationV3Source, func() error, func() error) {
				return observeShippedRegistrationImageAt(ctx, p, prior, runtime, pin)
			}
			if err := r.providers.adoptProgramRegistrations(run.ctx); err != nil {
				t.Fatal(err)
			}
			now, image, mark, ok := run.d.programSelfEntry(key)
			if !ok || now.State != registration.StatePendingApproval || now.Revision != before.Revision || now.Verification != registration.VerificationVerified ||
				image.FileKey == oldImage.FileKey || image.FileKey != identity.ProgramKey(program) || mark.Question != first.ID {
				t.Fatal("pending Keep did not follow the installer replacement", now, image, mark, ok)
			}
			if !keptServes(t, run) || r.providers.waitingReason(run.ctx, "ltx-2.5", "video") != approvalPendingReason {
				t.Fatal("kept chat and waiting video changed eligibility")
			}
			if group.question != "" || len(group.members) != 0 {
				t.Fatal("upgrade asked a grouped review", group.members)
			}
			restarted := &shippedProgramReview{report: func(err error) { t.Log(err) }}
			restarted.attach(run.k)
			if restarted.question != "" {
				t.Fatal("a restart turned the Keep question into a grouped review")
			}
			question := programKeepQuestion(t, run, key)
			if question.ID != first.ID || question.Key != first.Key || question.Key != asks.ConnectKey {
				t.Fatal("unexpected question after upgrade", question.ID, question.Key)
			}
			answer(t, run.f, question.ID, "keep")
			waitDirectory(t, run.d, func() bool {
				kept, found := programRegistrationNow(run.d, key)
				return found && kept.State == registration.StateEnabled
			})
			if why := r.providers.waitingReason(run.ctx, "ltx-2.5", "video"); why != "" {
				t.Fatal("video still waits after Keep on the installer replacement", why)
			}
		})
	}
}
