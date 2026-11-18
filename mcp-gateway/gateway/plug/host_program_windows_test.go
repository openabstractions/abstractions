package plug

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// DeclaredProgram looks in the declared package first, then in absolute
// PATH entries in order. A file of another publisher is skipped, a
// publisher that cannot be read stops the search, and nothing found is
// ErrNotFound. Stand-in files and registrations only.
func TestDeclaredProgramOrder(t *testing.T) {
	root := t.TempDir()
	pkg, first, second := filepath.Join(root, "pkg"), filepath.Join(root, "first"), filepath.Join(root, "second")
	place := func(dir, publisher string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "app"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "agent.exe")
		if dir == pkg {
			path = filepath.Join(dir, "app", "agent.exe")
		}
		if err := os.WriteFile(path, []byte(publisher), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	verify := verifyHeldPublisher
	registrations := packageRegistrations
	t.Cleanup(func() { verifyHeldPublisher, packageRegistrations = verify, registrations; declared.Store(nil) })
	verifyHeldPublisher = func(file *os.File) (string, error) {
		raw, err := os.ReadFile(file.Name())
		if err != nil {
			return "", err
		}
		if string(raw) == "unreadable" {
			return "", errors.New("the stand-in's signature cannot be read")
		}
		return string(raw), nil
	}
	var rows []packaged.Registration
	packageRegistrations = func(context.Context, string) ([]packaged.Registration, error) { return rows, nil }
	declareAgent(&registration.AgentHost{Program: "app/agent.exe", Signer: testSigner, PackageFamily: "Stand.In_family"})
	t.Setenv("PATH", strings.Join([]string{"relative", first, second}, string(os.PathListSeparator)))
	find := func() (Program, error) { return DeclaredProgram(t.Context()) }

	if _, err := find(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nothing installed: %v", err)
	}
	inPath := place(second, testSigner)
	if p, err := find(); err != nil || p.Path != inPath || p.Install != second {
		t.Fatalf("PATH only: %+v %v", p, err)
	}
	other := place(first, "authenticode-dn-sha256:another")
	if p, err := find(); err != nil || p.Path != inPath {
		t.Fatalf("another publisher's PATH copy first: %+v %v (%s)", p, err, other)
	}
	inPkg := place(pkg, testSigner)
	rows = []packaged.Registration{{Family: "Stand.In_family", Path: pkg}}
	if p, err := find(); err != nil || p.Path != inPkg || p.Install != "Stand.In_family" {
		t.Fatalf("package and PATH: %+v %v", p, err)
	}
	rows = append(rows, packaged.Registration{Family: "Stand.In_family", Path: root})
	if _, err := find(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("two registrations: %v", err)
	}
	rows = nil
	if err := os.WriteFile(other, []byte("unreadable"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := find(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unreadable publisher: %v", err)
	}
	// With no signer to check, no program is found, PATH copy or not.
	declareAgent(&registration.AgentHost{Program: "app/agent.exe"})
	if _, err := find(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no signer declared: %v", err)
	}
}
