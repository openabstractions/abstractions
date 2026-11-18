//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/hostfixture"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// The machine's python.exe with its Authenticode certificate table stripped
// and renamed, run as a real child, binds over the runtime's framed
// named-pipe transport and receives none of the composed runtime's
// account-wide defaults. tool.exe keeps its version resource, which names
// Python (asks.ScriptHostSubject); bare.exe has none and is excluded by its
// import of Py_Main (interpreter-image). An ordinary program of the same
// account receives each default.
func TestAStrippedRenamedPythonChildReceivesNoAccountDefault(t *testing.T) {
	python, ok := hostfixture.InstalledPython()
	if !ok {
		t.Skip("no Python interpreter runs here")
	}
	r := testRights(t, privatetest.Dir(t))
	if err := r.install(defaultActions, nil); err != nil {
		t.Fatal(err)
	}
	app := rwire.Subject{Account: r.owner, Program: filepath.Join(privatetest.Dir(t), "app.exe")}
	for _, c := range []struct {
		name        string
		dropVersion bool
		evidence    string
	}{
		{"tool.exe", false, identity.ForeignCodeSharedInterpreter},
		{"bare.exe", true, identity.ForeignCodeInterpreterImage},
	} {
		program := hostfixture.PythonBeside(t, python, filepath.Join(t.TempDir(), "bin"), c.name, c.dropVersion)
		if got := identity.ClassifyProgram(program, identity.Code{}).ForeignCode; got != c.evidence {
			t.Fatalf("%s reads evidence %q, want %q", c.name, got, c.evidence)
		}
		peer, done := pythonChildPeer(t, python, program)
		subject, err := enforce.SubjectFromPeer(peer)
		if err != nil {
			t.Fatal(err)
		}
		if !oasetup.SamePrograms(subject.Program, program) || subject.Account != r.owner {
			t.Fatalf("the child bound as %+v, want %s of %s", subject, program, r.owner)
		}
		ctx := rights.WithBoundPeer(t.Context(), peer)
		for _, d := range channelDefaults {
			if got := r.decide(ctx, subject, d.action, d.resource).Outcome; got != rwire.DecisionOutcomeNotGranted {
				t.Errorf("the stripped python child %s: %s on %s = %s, want not_granted", c.name, d.action, d.resource, got)
			}
			if got := r.decide(t.Context(), app, d.action, d.resource).Outcome; got != rwire.DecisionOutcomePermitted {
				t.Errorf("an ordinary program: %s on %s = %s, want permitted", d.action, d.resource, got)
			}
		}
		done()
	}
}

// pythonChildPeer runs program, a copy of the Python at python, as a child
// that sends one frame to a framed pipe listener and waits, and returns the
// peer the listener bound and a function that ends the call and the child.
func pythonChildPeer(t *testing.T, python, program string) (*identity.Peer, func()) {
	t.Helper()
	lifetime, cancel := context.WithTimeout(t.Context(), time.Minute)
	endpoint := shortMediationEndpoint(t)
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	script := "import struct,sys\n" +
		"f=open(sys.argv[1],'r+b',buffering=0)\n" +
		"f.write(struct.pack('>I',2)+b'{}')\n" +
		"f.read(1)\n"
	child := exec.CommandContext(lifetime, program, "-S", "-c", script, endpoint)
	child.Env = append(os.Environ(), "PYTHONHOME="+filepath.Dir(python))
	child.Stdout, child.Stderr = os.Stderr, os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		l.Close()
		child.Wait()
		cancel()
	}
	conn, err := l.Accept()
	if err != nil {
		stop()
		t.Fatal(err)
	}
	call, err := listen.ReceiveFramed(lifetime, conn, listen.Program, ownedApplicationFrameLimit)
	if err != nil {
		conn.Close()
		stop()
		t.Fatal(err)
	}
	peer, err := call.Peer()
	if err != nil {
		call.Close()
		stop()
		t.Fatal(err)
	}
	return peer, func() { call.Close(); stop() }
}
