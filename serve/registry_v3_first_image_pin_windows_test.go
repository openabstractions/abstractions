//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// An engine MSI places its unsigned program and its installation declaration
// in the per-machine tools folder while the runtime runs (preview
// 0.9.0-preview.20261206.1, fresh install check). The installation pass
// registers it without a Keep (shipped engine discovery ruling) and pins the
// bytes it held. The launch check and the review owner then admit that
// image, and a later write to the file reads program:changed.
func TestInstalledUnsignedEngineRegistersWithItsImagePinned(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, t.Name()...)
	machine := filepath.Join(t.TempDir(), "Program Files", "OpenAbstractions", "tools")
	if err := os.MkdirAll(filepath.Join(machine, installationDeclarationsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(machine, "lemonaded.exe")
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{machine} }

	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	p.installation = filepath.Join(machine, installationDeclarationsDir)
	engine := registry3LegacyFile(product.Lemonade, "lemonaded.exe")
	engine.Declaration.Arguments = []string{"serve", "--endpoint", "{endpoint}"}
	engine.Declaration.Contracts = []string{inference.ImageContract}
	engine.Declaration.Models = []string{"image:fixture"}
	registry3WriteLegacyRaw(t, p.installation, engine)

	if err := p.discoverProviderRegistrations(t.Context(), d, true); err != nil {
		t.Fatal(err)
	}
	key := identity.NormalizeSubjectProgram(program)
	row, found := programRegistrationNow(d, key)
	if !found || row.State != registration.StateEnabled || row.Verification == registration.VerificationChanged {
		t.Fatalf("installed engine registration: %+v found=%t", row, found)
	}
	source, _, err := d.programImage(t.Context(), key)
	digest := sha256.Sum256(data)
	if err != nil || source == nil || source.Proof != identity.ProofUnsigned || source.ImageSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("first image was not pinned to the installed bytes: %+v %v", source, err)
	}
	held, why := d.holdSavedProviderImage(t.Context(), *source)
	if held == nil || why != "" {
		t.Fatalf("launch check refused the installed image: %q", why)
	}
	held.Close()
	returned, current, err := captureReturnedProviderImage(t.Context(), program)
	if err != nil {
		t.Fatal(err)
	}
	reason := observedProviderChangeReason(returned, current, *source)
	returned.Close()
	if reason != "" {
		t.Fatalf("review owner read the installed image as %q", reason)
	}

	// A write in place keeps the file key; the pinned digest refuses it.
	tampered, err := os.OpenFile(program, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tampered.Write([]byte("tampered"))
	tampered.Close()
	if err != nil {
		t.Fatal(err)
	}
	if held, why := d.holdSavedProviderImage(t.Context(), *source); held != nil || why != programChangedReason {
		if held != nil {
			held.Close()
		}
		t.Fatalf("tampered image: held=%t why=%q", held != nil, why)
	}
}
