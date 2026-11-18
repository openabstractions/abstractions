package plugtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// Installed is the test binary installed as an integration's helper in an
// integrations folder of its own, with its manifests stamped as the
// installer stamps them, and served by isolated runtimes of the
// openabstractions program Runtime. Each account a test starts has a home
// of its own and reads the shared integrations folder.
type Installed struct {
	Runtime string // the openabstractions program, built with oa_identitytest
	Folder  string // the integrations folder
	Helper  string // the helper's program file
	// Env entries reach each account's runtime and the helper it starts.
	Env []string

	// Person is the account's home; Work holds its logs and state.
	Person, Work string
	binding      facade.Binding
	cmd          *exec.Cmd
	t            *testing.T
	isolated     string
}

// SignedStandIn is a program with an embedded Authenticode signature this
// computer trusts, and its signer key: a test copies it where an app's
// program lies and names its key as the app's signer.
func SignedStandIn() (path, key string, ok bool) {
	for _, candidate := range []string{
		filepath.Join(os.Getenv("ProgramFiles"), "Git", "cmd", "git.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Git", "git-cmd.exe"),
	} {
		if _, _, key, err := identity.VerifyFilePublisher(candidate, nil); err == nil && key != "" {
			return candidate, key, true
		}
	}
	return "", "", false
}

// Install copies this test binary to name in a new integrations folder,
// stamps the two manifests into it and writes the connect.json our
// installers write, naming by as the account that ran the installer. The
// runtime is OA_CONTRACT_RUNTIME, else the serve package at serve built
// for the test with the tag oa_identitytest.
func Install(t *testing.T, name string, application, panel []byte, by, serve string) Installed {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in := Installed{Folder: filepath.Join(t.TempDir(), "integrations")}
	in.Helper = filepath.Join(in.Folder, ContractName, name)
	if err := os.MkdirAll(filepath.Dir(in.Helper), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in.Helper, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	application, panel, err = ContractDocuments(application, panel)
	if err != nil {
		t.Fatal(err)
	}
	if err := StampManifests(in.Helper, application, panel); err != nil {
		t.Fatal(err)
	}
	if by != "" {
		record, err := json.Marshal(map[string]any{"format": 3, "program": in.Helper, "install": fmt.Sprintf("%x", time.Now().UnixNano()), "installed_by": by})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(in.Helper), "connect.json"), record, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in.Runtime = os.Getenv("OA_CONTRACT_RUNTIME")
	if in.Runtime != "" {
		return in
	}
	// The build goes in the test's own folder, which the test removes.
	program := filepath.Join(t.TempDir(), "openabstractions.exe")
	build := exec.CommandContext(t.Context(), "go", "build", "-tags", "oa_identitytest", "-o", program, ".")
	build.Dir = serve
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the runtime: %v\n%s", err, out)
	}
	in.Runtime = program
	return in
}

// accountsStarted counts the accounts this test process started.
var accountsStarted atomic.Int64

// Account starts an isolated runtime for a new account home that reads
// in's integrations folder. prepare, when set, fills the home first, as
// the person's apps left it.
func (in Installed) Account(t *testing.T, prepare func(person string)) *Installed {
	t.Helper()
	a := in
	a.t, a.Work = t, t.TempDir()
	a.Person = filepath.Join(a.Work, "person")
	if _, _, _, err := makeFixtureHome(a.Person); err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(a.Person)
	}
	a.isolated = fmt.Sprintf("in-%d-%d", time.Now().UnixNano()%1e10, accountsStarted.Add(1))
	t.Cleanup(func() {
		a.stop()
		if t.Failed() {
			for _, name := range []string{"runtime.stderr.log", filepath.Join("person", "helper.stderr.log")} {
				raw, _ := readShared(filepath.Join(a.Work, name))
				t.Logf("%s, last part:\n%s", name, raw[max(0, len(raw)-16384):])
			}
		}
	})
	a.Restart()
	return &a
}

func (a *Installed) stop() {
	if a.cmd != nil {
		_ = a.cmd.Process.Kill()
		_, _ = a.cmd.Process.Wait()
		a.cmd = nil
	}
}

// Restart stops the account's runtime, if one runs, and starts it again
// on the same state.
func (a *Installed) Restart() {
	t := a.t
	t.Helper()
	a.stop()
	logs := func(name string) *os.File {
		f, err := os.OpenFile(filepath.Join(a.Work, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home, err := fixtureHomeEnv(a.Person, map[string]string{"runtime_program": a.Runtime})
	if err != nil {
		t.Fatal(err)
	}
	env := append(append(home, "OA_IDENTITYTEST_MACHINE_OWNED="+filepath.Dir(a.Folder)), a.Env...)
	cmd, endpoint, err := StartRuntime(t.Context(), RuntimeStart{
		Program: a.Runtime, Isolated: a.isolated, StateDir: filepath.Join(a.Work, "state"), Operator: self,
		Stdout: logs("runtime.stdout.log"), Stderr: logs("runtime.stderr.log"), Env: env,
		Prepare: func(c *exec.Cmd) { c.Args = append(c.Args, "--integrations-folder", a.Folder) },
	})
	if err != nil {
		t.Fatalf("start the runtime: %v (logs in %s)", err, a.Work)
	}
	a.cmd = cmd
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	machine := facade.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(a.Runtime))})
	ctx, cancel := a.deadline()
	defer cancel()
	a.binding, err = machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
}

// deadline is the test's context, ending a tenth of the remaining time
// before the test's own limit so a failure still logs.
func (a *Installed) deadline() (context.Context, context.CancelFunc) {
	if deadline, ok := a.t.Deadline(); ok {
		return context.WithDeadline(a.t.Context(), deadline.Add(-time.Until(deadline)/10))
	}
	return context.WithCancel(a.t.Context())
}

// Operator is the Apps page's client on the account's runtime: this test
// program is the isolated runtime's operator.
func (a *Installed) Operator() *applications.ApplicationsOperatorClient {
	ctx, cancel := a.deadline()
	a.t.Cleanup(cancel)
	return applications.NewApplicationsOperatorClient(a.binding.Transport().WithContext(ctx))
}

// WaitRow reads the account's Apps rows until the helper's row satisfies
// done, and returns it. A row that never does fails the test with the last
// row read.
func (a *Installed) WaitRow(done func(applications.ApplicationConnection) bool) applications.ApplicationConnection {
	t := a.t
	t.Helper()
	ctx, cancel := a.deadline()
	defer cancel()
	operator := applications.NewApplicationsOperatorClient(a.binding.Transport().WithContext(ctx))
	cursor := ""
	var last applications.ApplicationConnection
	for ctx.Err() == nil {
		wait := int64(30000)
		if deadline, ok := ctx.Deadline(); ok {
			wait = max(0, min(wait, time.Until(deadline).Milliseconds()/4))
		}
		page, err := operator.ObserveConnections(cursor, wait)
		if ctx.Err() != nil {
			break
		}
		if err != nil || page.Outcome != applications.OutcomePage {
			t.Fatalf("ObserveConnections: %+v %v (logs in %s)", page, err, a.Work)
		}
		cursor = page.Cursor
		for _, row := range page.Applications {
			if row.Application == ContractName {
				last = row
				if done(row) {
					return row
				}
			}
		}
	}
	t.Fatalf("the helper's row never read as the test waits for; last %+v (logs in %s)", last, a.Work)
	return last
}
