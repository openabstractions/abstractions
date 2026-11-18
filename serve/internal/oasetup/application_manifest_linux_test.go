//go:build oa_identitytest

package oasetup

import (
	"bytes"
	"crypto/x509/pkix"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// TestLinuxBesideDocumentsSignedByTheProgramsCertificateCount: a signed
// program's application manifest and Panel manifest count when each one's
// own .p7s verifies by the program's certificate, and a change to either
// document after the hold fails Recheck.
func TestLinuxBesideDocumentsSignedByTheProgramsCertificateCount(t *testing.T) {
	signer := ListedLinuxSigner(t)
	program := LinuxSignedProgram(t, &signer)
	app, panel := []byte(`{"application":"acme"}`), []byte(`{"panel":"acme"}`)
	WriteSignedBeside(t, program, ApplicationManifestBeside, app, &signer)
	WriteSignedBeside(t, program, PanelManifestBeside, panel, &signer)
	held, err := OpenSignedApplicationManifest(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if !held.Signed || !bytes.Equal(held.Bytes, app) || !bytes.Equal(held.Panel, panel) {
		t.Fatalf("signed %v, manifest %q, panel %q", held.Signed, held.Bytes, held.Panel)
	}
	if err := os.WriteFile(program+PanelManifestBeside, []byte(`{"panel":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := held.Recheck(t.Context()); err == nil || !strings.Contains(err.Error(), PanelManifestBeside) {
		t.Fatalf("Recheck after the Panel manifest changed: %v", err)
	}
}

// TestLinuxPanelManifestWithoutItsSignatureDeclaresNothing: a signed
// program's Panel manifest without a signature, signed by another
// certificate, or a link declares nothing while the application manifest
// still counts. A Panel manifest above its bound declares nothing. An unsigned
// program's documents are read as they are.
func TestLinuxPanelManifestWithoutItsSignatureDeclaresNothing(t *testing.T) {
	signer := ListedLinuxSigner(t)
	stranger := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Stranger"}, nil, false)
	app, panel := []byte(`{"application":"acme"}`), []byte(`{"panel":"acme"}`)
	for _, c := range []struct {
		name  string
		write func(t *testing.T, program string)
	}{
		{"unsigned", func(t *testing.T, program string) { WriteSignedBeside(t, program, PanelManifestBeside, panel, nil) }},
		{"another certificate", func(t *testing.T, program string) {
			WriteSignedBeside(t, program, PanelManifestBeside, panel, &stranger)
		}},
		{"rewritten after signing", func(t *testing.T, program string) {
			WriteSignedBeside(t, program, PanelManifestBeside, panel, &signer)
			WriteBeside(t, program, PanelManifestBeside, []byte(`{"panel":"rewritten"}`))
		}},
		{"link", func(t *testing.T, program string) {
			target := program + ".elsewhere"
			WriteSignedBeside(t, program, ".elsewhere", panel, &signer)
			WriteBeside(t, program, PanelManifestBeside+identity.DetachedSignatureSuffix, signer.Sign(t, panel))
			if err := os.Symlink(target, program+PanelManifestBeside); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			program := LinuxSignedProgram(t, &signer)
			WriteSignedBeside(t, program, ApplicationManifestBeside, app, &signer)
			c.write(t, program)
			held, err := OpenSignedApplicationManifest(t.Context(), fileid.Self, program)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			if !held.Signed || !bytes.Equal(held.Bytes, app) || held.Panel != nil {
				t.Fatalf("signed %v, manifest %q, panel %q: want the Panel manifest to declare nothing", held.Signed, held.Bytes, held.Panel)
			}
		})
	}
	t.Run("above its bound", func(t *testing.T) {
		program := LinuxSignedProgram(t, &signer)
		WriteSignedBeside(t, program, ApplicationManifestBeside, app, &signer)
		WriteSignedBeside(t, program, PanelManifestBeside, bytes.Repeat([]byte(" "), manifest.MaxPanelManifestBytes+1), &signer)
		held, err := OpenSignedApplicationManifest(t.Context(), fileid.Self, program)
		if err != nil {
			t.Fatalf("a Panel manifest above its bound refused the program: %v", err)
		}
		defer held.Close()
		if held.Panel != nil || !bytes.Equal(held.Bytes, app) {
			t.Fatal("a Panel manifest above its bound declared something")
		}
	})
	t.Run("unsigned program", func(t *testing.T) {
		program := LinuxSignedProgram(t, nil)
		WriteSignedBeside(t, program, ApplicationManifestBeside, app, nil)
		WriteSignedBeside(t, program, PanelManifestBeside, panel, nil)
		held, err := OpenSignedApplicationManifest(t.Context(), fileid.Self, program)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		if held.Signed || !bytes.Equal(held.Bytes, app) || !bytes.Equal(held.Panel, panel) {
			t.Fatalf("signed %v, manifest %q, panel %q", held.Signed, held.Bytes, held.Panel)
		}
	})
}
