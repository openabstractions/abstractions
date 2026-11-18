//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// TestAccountPackageRootStandsOnItsObservedImage registers a package root in
// the person's own folder by the image the registration observes. With the
// path check saying yes, an unsigned image and another publisher's image wait
// for the person's Keep; an image bound and trusted with the running
// OpenAbstractions' signer registers at once. The installation pass pins the
// unsigned image it read: the Keep is for that image, and the
// unchanged file never reads as changed. A signed image stands by its
// signer and keeps no image digest.
func TestAccountPackageRootStandsOnItsObservedImage(t *testing.T) {
	for _, c := range []struct {
		name          string
		signed, ours  bool
		wantsApproval bool
	}{
		{"unsigned", false, false, true},
		{"another publisher", true, false, true},
		{"our signer", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, declarations := newInstallationDir(t)
			entry, archive := providerPackageArchive(t, "invented", nil)
			account := withCatalogEntries(t, entry)
			root, err := writePackageRoot(entry, archive, account)
			if err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(root, "invented-provider.exe")
			p, d, _ := registry3LegacyFixture(t)
			t.Cleanup(func() { p.Close() })
			p.installation = declarations
			signedByRuntimeSigner(t, program)
			if !p.packageStanding(program, "invented") {
				t.Fatal("the path check does not vouch for the root")
			}
			savedVerify, savedHeld := verifyRegistryHeldImage, standingSameSignerHeld
			t.Cleanup(func() { verifyRegistryHeldImage, standingSameSignerHeld = savedVerify, savedHeld })
			if c.signed {
				verifyRegistryHeldImage = func(*os.File, *identity.Options) (identity.Code, identity.Proof, error) {
					return identity.Code{Trusted: true, Subject: "Invented Publisher"}, identity.ProofBound, nil
				}
			}
			standingSameSignerHeld = func(*os.File) bool { return c.ours }

			if err := p.discoverProviderRegistrations(t.Context(), d, true); err != nil {
				t.Fatal(err)
			}
			key := identity.NormalizeSubjectProgram(program)
			row, found := programRegistrationNow(d, key)
			if !found {
				t.Fatal("the root did not register")
			}
			if waits := row.State == registration.StatePendingApproval; waits != c.wantsApproval {
				t.Fatalf("state %v, waiting for the Keep %t, want %t", row.State, waits, c.wantsApproval)
			}
			b, err := os.ReadFile(program)
			if err != nil {
				t.Fatal(err)
			}
			read := sha256.Sum256(b)
			want := ""
			if !c.signed {
				want = hex.EncodeToString(read[:])
			}
			if source, _, err := d.programImage(t.Context(), key); err != nil || source == nil || !strings.EqualFold(source.ImageSHA256, want) {
				t.Fatalf("pinned image %+v %v, want digest %q", source, err, want)
			}
		})
	}
}
