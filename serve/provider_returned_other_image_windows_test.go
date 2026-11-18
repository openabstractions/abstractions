package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// An upgrade from 0.8.1 removes the Lemonade program its core shipped and
// keeps its registration. The component installer later writes another
// build at the same path and its declaration into the installation's
// declarations folder. That folder change alone must read the returned image
// as changed and leave it for the person's review.
func TestReturnedOtherProviderImageIsReviewedWhenTheInstallationChanges(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	prepareSavedProviderFixture(t, r, run)
	first := registry3RegisterUnsigned(t, r, run, caller, program)
	question := programKeepQuestion(t, run, first.Key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, first.Key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	r.providers.followReturnedProviderImages(run.ctx)
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	list, _, err := r.providers.list()
	if err != nil || len(list) != 1 || list[0].Why != programMissingReason {
		t.Fatalf("removed program: %+v %v", list, err)
	}
	r.providers.installation = filepath.Join(t.TempDir(), oasetup.InstallationDeclarationsDir)
	if err := os.Mkdir(r.providers.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(run.ctx)
	defer cancel()
	r.providers.followInstallationDiscovery(ctx)
	defer func() {
		(*r.providers.installationWatch.Load())()
		r.providers.installationDiscovery.Load().Stop()
	}()
	// The pass the watch requests when it arms ends before the file returns.
	if err := r.providers.installationDiscovery.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, append(raw, 0), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.providers.installation, "component.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, first.Key)
		return found && row.Verification == registration.VerificationChanged
	})
	list, _, err = r.providers.list()
	if err != nil || len(list) != 1 || list[0].Readiness != legacy.DeclarationReadinessDisabled || list[0].Why != programChangedReason {
		t.Fatalf("returned other image: %+v %v", list, err)
	}
}
