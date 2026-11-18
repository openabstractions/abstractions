//go:build oa_identitytest

package main

import (
	"bytes"
	"crypto/x509/pkix"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// linuxSignedProgram writes a copy of /usr/bin/true under the home folder,
// signed by signer when signer is not nil, and is its path.
func linuxSignedProgram(t *testing.T, signer *identity.IdentityTestSigner) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, "oa-beside-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	program := filepath.Join(dir, "acme-helper")
	image, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	image = append(image, t.Name()...)
	if err := os.WriteFile(program, image, 0o700); err != nil {
		t.Fatal(err)
	}
	if signer != nil {
		writeBeside(t, program, identity.DetachedSignatureSuffix, signer.Sign(t, image))
	}
	return program
}

func writeBeside(t *testing.T, program, leaf string, data []byte) {
	t.Helper()
	if err := os.WriteFile(program+leaf, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSignedBeside writes a document beside program and, when signer is
// not nil, its detached signature.
func writeSignedBeside(t *testing.T, program, leaf string, data []byte, signer *identity.IdentityTestSigner) {
	t.Helper()
	writeBeside(t, program, leaf, data)
	if signer != nil {
		writeBeside(t, program, leaf+identity.DetachedSignatureSuffix, signer.Sign(t, data))
	}
}

func listedLinuxSigner(t *testing.T) identity.IdentityTestSigner {
	t.Helper()
	signer := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Developer"}, nil, false)
	// The trust list folder resolves at its first use; resolving it first
	// keeps the list the test sets.
	identity.DevTrustFolder()
	identity.IdentityTestDevTrust(t, []identity.DevKey{signer.DevKey("acme")})
	return signer
}

// TestLinuxBesideDocumentsSignedByTheProgramsCertificateCount: a signed
// program's application manifest and Panel manifest count when each one's
// own .p7s verifies by the program's certificate, and a change to either
// document after the hold fails Recheck.
func TestLinuxBesideDocumentsSignedByTheProgramsCertificateCount(t *testing.T) {
	signer := listedLinuxSigner(t)
	program := linuxSignedProgram(t, &signer)
	app, panel := []byte(`{"application":"acme"}`), []byte(`{"panel":"acme"}`)
	writeSignedBeside(t, program, applicationManifestBeside, app, &signer)
	writeSignedBeside(t, program, panelManifestBeside, panel, &signer)
	held, err := openSignedApplicationManifest(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if !held.Signed || !bytes.Equal(held.Bytes, app) || !bytes.Equal(held.Panel, panel) {
		t.Fatalf("signed %v, manifest %q, panel %q", held.Signed, held.Bytes, held.Panel)
	}
	if err := os.WriteFile(program+panelManifestBeside, []byte(`{"panel":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := held.Recheck(t.Context()); err == nil || !strings.Contains(err.Error(), panelManifestBeside) {
		t.Fatalf("Recheck after the Panel manifest changed: %v", err)
	}
}

// TestLinuxPanelManifestWithoutItsSignatureDeclaresNothing: a signed
// program's Panel manifest without a signature, signed by another
// certificate, or a link declares nothing while the application manifest
// still counts. A Panel manifest above its bound declares nothing. An unsigned
// program's documents are read as they are.
func TestLinuxPanelManifestWithoutItsSignatureDeclaresNothing(t *testing.T) {
	signer := listedLinuxSigner(t)
	stranger := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Stranger"}, nil, false)
	app, panel := []byte(`{"application":"acme"}`), []byte(`{"panel":"acme"}`)
	for _, c := range []struct {
		name  string
		write func(t *testing.T, program string)
	}{
		{"unsigned", func(t *testing.T, program string) { writeSignedBeside(t, program, panelManifestBeside, panel, nil) }},
		{"another certificate", func(t *testing.T, program string) {
			writeSignedBeside(t, program, panelManifestBeside, panel, &stranger)
		}},
		{"rewritten after signing", func(t *testing.T, program string) {
			writeSignedBeside(t, program, panelManifestBeside, panel, &signer)
			writeBeside(t, program, panelManifestBeside, []byte(`{"panel":"rewritten"}`))
		}},
		{"link", func(t *testing.T, program string) {
			target := program + ".elsewhere"
			writeSignedBeside(t, program, ".elsewhere", panel, &signer)
			writeBeside(t, program, panelManifestBeside+identity.DetachedSignatureSuffix, signer.Sign(t, panel))
			if err := os.Symlink(target, program+panelManifestBeside); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			program := linuxSignedProgram(t, &signer)
			writeSignedBeside(t, program, applicationManifestBeside, app, &signer)
			c.write(t, program)
			held, err := openSignedApplicationManifest(t.Context(), fileid.Self, program)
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
		program := linuxSignedProgram(t, &signer)
		writeSignedBeside(t, program, applicationManifestBeside, app, &signer)
		writeSignedBeside(t, program, panelManifestBeside, bytes.Repeat([]byte(" "), manifest.MaxPanelManifestBytes+1), &signer)
		held, err := openSignedApplicationManifest(t.Context(), fileid.Self, program)
		if err != nil {
			t.Fatalf("a Panel manifest above its bound refused the program: %v", err)
		}
		defer held.Close()
		if held.Panel != nil || !bytes.Equal(held.Bytes, app) {
			t.Fatal("a Panel manifest above its bound declared something")
		}
	})
	t.Run("unsigned program", func(t *testing.T) {
		program := linuxSignedProgram(t, nil)
		writeSignedBeside(t, program, applicationManifestBeside, app, nil)
		writeSignedBeside(t, program, panelManifestBeside, panel, nil)
		held, err := openSignedApplicationManifest(t.Context(), fileid.Self, program)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		if held.Signed || !bytes.Equal(held.Bytes, app) || !bytes.Equal(held.Panel, panel) {
			t.Fatalf("signed %v, manifest %q, panel %q", held.Signed, held.Bytes, held.Panel)
		}
	})
}
