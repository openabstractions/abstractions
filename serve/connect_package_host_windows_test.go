//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type fakePackageImage struct{ program, key string }

func (f fakePackageImage) Program() string { return f.program }
func (f fakePackageImage) FileKey() string { return f.key }
func (fakePackageImage) Close() error      { return nil }

// A Connect host declared as an MSIX package is held from the installed
// package: a missing package and another signer are refused, and box
// launch stays path only.
func TestConnectHoldsADeclaredPackageHost(t *testing.T) {
	program, code, key := signedRuntimeImageFixture(t)
	f, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	fileKey, err := fileid.FileKeyOf(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	installed := true
	saved := openInstalledPackageImage
	t.Cleanup(func() { openInstalledPackageImage = saved })
	openInstalledPackageImage = func(_ context.Context, family, rel string) (packageImage, error) {
		if !installed || family != "Vendor.App_aaaaaaaaaaaaa" || rel != "app/vendor.exe" {
			return nil, packaged.ErrNotRegistered
		}
		return fakePackageImage{program, fileKey}, nil
	}
	host := &registrationwire.AgentHost{PackageFamily: "Vendor.App_aaaaaaaaaaaaa", Program: "app/vendor.exe", Signer: key}

	held, source, err := holdManifestConnectHost(t.Context(), host)
	if err != nil {
		t.Fatalf("the installed package's program was refused: %v", err)
	}
	if !identity.SameSubjectProgram(held.program, program) || source.Code != code || !source.signed() {
		t.Fatalf("held %q, source %+v", held.program, source)
	}
	held.Close()

	wrong := "authenticode-dn-sha256:" + strings.Repeat("0", 64)
	if wrong == key {
		wrong = "authenticode-dn-sha256:" + strings.Repeat("1", 64)
	}
	if got, _, err := holdManifestConnectHost(t.Context(), &registrationwire.AgentHost{PackageFamily: host.PackageFamily, Program: host.Program, Signer: wrong}); err == nil || got != nil {
		t.Fatal("a package program with another signer was held")
	}
	if got, _, err := holdDeclaredBoxHostUnder(t.Context(), host, t.TempDir()); err == nil || got != nil {
		t.Fatal("box launch held a package host")
	}
	installed = false
	if got, _, err := holdManifestConnectHost(t.Context(), host); !errors.Is(err, packaged.ErrNotRegistered) || got != nil {
		t.Fatalf("a package that is not installed answered %v", err)
	}
}
