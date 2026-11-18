package plugtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"
)

// RuntimeVariable names the environment variable RunContract sets for a
// plug test binary: JSON {"runtime_program", "endpoint"}.
const RuntimeVariable = "OA_PLUGTEST_RUNTIME"

// PersonVariable names the fixture home the plug test binary runs in.
// USERPROFILE or HOME, APPDATA and LOCALAPPDATA must point into it.
const PersonVariable = "OA_TEST_PERSON"

// OwnNamesVariable, set to "1", keeps the plug's own application and Panel
// names: a test that registers and starts the plug under its shipped name
// sets it. Unset, Main serves the plug under ContractName.
const OwnNamesVariable = "OA_PLUGTEST_OWN_NAMES"

// NameVariable and TitleVariable, when set, replace ContractName and
// ContractTitle: a journey runs one plug test image under several names, one
// per stand-in app. A name outside lowercase letters, digits and hyphens is
// ignored.
const (
	NameVariable  = "OA_PLUGTEST_NAME"
	TitleVariable = "OA_PLUGTEST_TITLE"
)

// logsVariable names the folder where a plug test binary the runtime started
// keeps a copy of its standard error and output. The plugs a contract test
// starts itself keep their own logs and get it empty.
const logsVariable = "OA_PLUGTEST_LOGS"

// keepStartedOutput copies this process's standard error and output into
// logsVariable's folder as started-<pid>.stderr.log and .stdout.log, while
// both still reach their original destinations.
func keepStartedOutput() {
	dir := os.Getenv(logsVariable)
	if dir == "" || !filepath.IsAbs(dir) {
		return
	}
	tee := func(original **os.File, suffix string) {
		file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("started-%d.%s.log", os.Getpid(), suffix)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		read, write, err := os.Pipe()
		if err != nil {
			_ = file.Close()
			return
		}
		destination := *original
		*original = write
		go func() {
			_, _ = io.Copy(keptOutput{file: file, original: destination}, read)
			_ = file.Close()
		}()
	}
	tee(&os.Stderr, "stderr")
	tee(&os.Stdout, "stdout")
	// The standard logger kept the earlier standard error.
	log.SetOutput(os.Stderr)
}

// keptOutput writes to the test's file first. The original output of a
// process the runtime started can refuse a write; the copy goes on.
type keptOutput struct{ file, original io.Writer }

func (o keptOutput) Write(p []byte) (int, error) {
	n, err := o.file.Write(p)
	_, _ = o.original.Write(p)
	return n, err
}

// Main is a plug test binary's entry. The author's TestMain calls it first:
//
//	func TestMain(m *testing.M) {
//		if code, ok := plugtest.Main(host, application, panel); ok {
//			os.Exit(code)
//		}
//		os.Exit(m.Run())
//	}
//
// It returns ok false when RuntimeVariable is unset. Otherwise it runs
// plug.Main against the runtime the variable names, verified by its program
// path, with its documents as ContractDocuments rewrites them unless
// OwnNamesVariable keeps the plug's own names, and returns the exit code. It refuses a relative runtime_program and
// a process whose home folders lie outside PersonVariable's fixture home.
// A missing endpoint means ABSTRACTION_RUNTIME_ENDPOINT.
func Main(host plug.Host, application, panel []byte) (code int, ok bool) {
	raw := os.Getenv(RuntimeVariable)
	if raw == "" {
		return 0, false
	}
	if err := testBinaryOnly(testing.Testing()); err != nil {
		fmt.Fprintln(os.Stderr, "plugtest:", err)
		return 2, true
	}
	keepStartedOutput()
	var cfg struct {
		RuntimeProgram string `json:"runtime_program"`
		Endpoint       string `json:"endpoint"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil || !filepath.IsAbs(cfg.RuntimeProgram) {
		fmt.Fprintln(os.Stderr, "plugtest: "+RuntimeVariable+" needs an absolute runtime_program")
		return 2, true
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = os.Getenv("ABSTRACTION_RUNTIME_ENDPOINT")
	}
	if cfg.Endpoint == "" {
		fmt.Fprintln(os.Stderr, "plugtest: no runtime endpoint")
		return 2, true
	}
	person := os.Getenv(PersonVariable)
	if person == "" || !samePath(firstSet(os.Getenv("USERPROFILE"), os.Getenv("HOME")), person) ||
		!within(os.Getenv("APPDATA"), person) || !within(os.Getenv("LOCALAPPDATA"), person) {
		fmt.Fprintln(os.Stderr, "plugtest: refused; "+PersonVariable+" must name a fixture home that USERPROFILE or HOME, APPDATA and LOCALAPPDATA point into")
		return 2, true
	}
	who, err := identity.Self()
	if err != nil {
		fmt.Fprintln(os.Stderr, "plugtest:", err)
		return 1, true
	}
	expected := listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(cfg.RuntimeProgram))}
	endpoint := cfg.Endpoint
	plugruntime.Machine = func() *facade.Machine { return facade.NewVerified(endpoint, expected) }
	plugruntime.Selection = func(context.Context) (bootstrap.Selection, error) {
		return bootstrap.Selection{Endpoint: endpoint, Server: expected, EndpointFromEnvironment: true}, nil
	}
	if os.Getenv(OwnNamesVariable) == "1" {
		return plug.Main(host, application, panel), true
	}
	// A plug whose agent has its own start tools keeps them under the
	// contract's name.
	var named struct {
		Name string `json:"name"`
	}
	name, title := standInIdentity(os.Getenv(NameVariable), os.Getenv(TitleVariable))
	if json.Unmarshal(application, &named) == nil && named.Name != "" {
		agentconn.ServeAgentAs(name, named.Name)
	}
	application, panel, err = namedDocuments(application, panel, name, title)
	if err != nil {
		fmt.Fprintln(os.Stderr, "plugtest:", err)
		return 2, true
	}
	return plug.Main(host, application, panel), true
}

// testBinaryOnly refuses a process other than a Go test binary: only a test
// binary takes its runtime from RuntimeVariable. A shipped plug keeps the
// installed runtime plugruntime selects.
func testBinaryOnly(testBinary bool) error {
	if !testBinary {
		return errors.New("refused; " + RuntimeVariable + " names a runtime only for a Go test binary")
	}
	return nil
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func samePath(a, b string) bool {
	return a != "" && identity.SamePathName(filepath.Clean(a), filepath.Clean(b))
}

// within reports whether path lies inside root; an unset variable counts,
// as on a platform without it.
func within(path, root string) bool {
	if path == "" {
		return true
	}
	path, root = filepath.Clean(path), filepath.Clean(root)
	return identity.SamePathName(path, root) || identity.PathNameWithin(path, root)
}
