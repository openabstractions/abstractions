//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type fakePackageImage struct {
	f   *os.File
	key string
}

func (p *fakePackageImage) Program() string             { return p.f.Name() }
func (p *fakePackageImage) FileKey() string             { return p.key }
func (p *fakePackageImage) File() *os.File              { return p.f }
func (p *fakePackageImage) Check(context.Context) error { return nil }
func (p *fakePackageImage) Close() error                { return p.f.Close() }

// A Connect host declared as an MSIX package is held from the installed
// package's held image and opens no path: the program sits under a folder
// this account may not open, as WindowsApps is for a standard account. A
// missing package and another signer are refused, and box launch stays path
// only.
func TestConnectHoldsADeclaredPackageHost(t *testing.T) {
	fixture, code, key := signedRuntimeImageFixture(t)
	root := filepath.Join(t.TempDir(), "WindowsApps")
	program := filepath.Join(root, "Vendor.App_1.0.0.0_x64__aaaaaaaaaaaaa", "vendor.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, fixture, program)

	installed := true
	saved := openInstalledPackageImage
	t.Cleanup(func() { openInstalledPackageImage = saved })
	openInstalledPackageImage = func(_ context.Context, family, rel string) (oasetup.PackageImage, error) {
		if !installed || family != "Vendor.App_aaaaaaaaaaaaa" || rel != "vendor.exe" {
			return nil, packaged.ErrNotRegistered
		}
		f, err := os.Open(program)
		if err != nil {
			return nil, err
		}
		k, err := fileid.FileKeyOf(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &fakePackageImage{f, k}, nil
	}
	who, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("icacls", root, "/deny", who.Username+":(RD)").CombinedOutput(); err != nil {
		t.Fatalf("deny %s: %v %s", root, err, out)
	}
	t.Cleanup(func() { exec.Command("icacls", root, "/remove:d", who.Username).Run() })
	if f, err := os.Open(root); err == nil {
		f.Close()
		t.Fatal("the denied folder still opens")
	}
	host := &registrationwire.AgentHost{PackageFamily: "Vendor.App_aaaaaaaaaaaaa", Program: "vendor.exe", Signer: key}

	held, source, err := holdManifestConnectHost(t.Context(), host)
	if err != nil {
		t.Fatalf("the installed package's program was refused: %v", err)
	}
	if !identity.SameSubjectProgram(held.Program, program) || source.Code != code || !source.signed() {
		t.Fatalf("held %q, source %+v", held.Program, source)
	}
	if err := held.Recheck(t.Context()); err != nil {
		t.Fatalf("recheck: %v", err)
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
