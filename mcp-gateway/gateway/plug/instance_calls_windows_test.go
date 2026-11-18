package plug

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// declaredHost finds its program through DeclaredProgram in each fact, as
// the Codex host does.
type declaredHost struct{ turnHost }

func (*declaredHost) Program(ctx context.Context) (Program, error) { return DeclaredProgram(ctx) }
func (*declaredHost) Running(ctx context.Context) (bool, error) {
	_, err := DeclaredProgram(ctx)
	return false, err
}
func (*declaredHost) Connection(ctx context.Context) (Connection, error) {
	_, err := DeclaredProgram(ctx)
	return Connection{Connected: err == nil}, err
}

// One connection read reads the declared program's publisher once, whatever
// number of its facts look the program up.
func TestOneConnectionReadReadsThePublisherOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.exe"), []byte(testSigner), 0o600); err != nil {
		t.Fatal(err)
	}
	verify, registrations := verifyHeldPublisher, packageRegistrations
	t.Cleanup(func() { verifyHeldPublisher, packageRegistrations = verify, registrations; declared.Store(nil) })
	var reads atomic.Int32
	verifyHeldPublisher = func(file *os.File) (string, error) {
		reads.Add(1)
		raw, err := os.ReadFile(file.Name())
		return string(raw), err
	}
	packageRegistrations = func(context.Context, string) ([]packaged.Registration, error) { return nil, nil }
	declareAgent(&registration.AgentHost{Program: "agent.exe", Signer: testSigner})
	t.Setenv("PATH", dir)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	i := &plugInstance{host: &declaredHost{}, instance: "inst-1"}
	i.hostProperties(t.Context())
	if n := reads.Load(); n != 1 {
		t.Fatalf("one connection read read the publisher %d times", n)
	}
}
