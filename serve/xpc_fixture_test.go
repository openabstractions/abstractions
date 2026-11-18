package main

import (
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// The oa_xpctest build (xpc_hook_test.go) replaces these with xpctest's: on
// macOS the tests then run inside a launchd job that owns an isolated XPC
// namespace. Other builds run in place on the stream transport.
var (
	xpcMain        = func(run func() int) int { return run() }
	xpcEndpointFor = func(string) (string, bool) { return "", false }
	xpcNamespaces  = func() []string { return nil }
	xpcSignProgram = func(string) error { return nil }
)

// signBuilt signs a program the test built, as program proof over XPC
// requires on macOS (xpctest.SignProgram in the oa_xpctest build).
func signBuilt(t testing.TB, program string) {
	t.Helper()
	if err := xpcSignProgram(program); err != nil {
		t.Fatal(err)
	}
}

var xpcNextNamespace atomic.Uint32

// xpcRuntimeNamespace names the job namespace the next whole runtime takes,
// alternating between the job's two, so a test can run two runtimes side by
// side and consecutive tests listen on different names. ok is false outside
// the job.
func xpcRuntimeNamespace() (string, bool) {
	names := xpcNamespaces()
	if len(names) == 0 {
		return "", false
	}
	return names[int(xpcNextNamespace.Add(1)-1)%len(names)], true
}

// xpcRuntime parses a whole runtime in the next job namespace, as
// `serve runtime --isolated <namespace> --xpc` names its services, with
// extra flags after. ok is false outside the job.
func xpcRuntime(t *testing.T, extra ...string) (runtimeFlags, []string, bool) {
	t.Helper()
	namespace, ok := xpcRuntimeNamespace()
	if !ok {
		return runtimeFlags{}, nil, false
	}
	args := append([]string{"--isolated", namespace, "--xpc"}, extra...)
	// The test binary is no trusted installation: the provider anchor stays
	// the fixture's, and installed names are placeholders nothing serves.
	providerAnchor := mustProviderEndpoint(t, "provider-v1")
	endpointFor := func(service string) (string, error) {
		if service == "provider-v1" {
			return providerAnchor, nil
		}
		return bootstrap.IsolatedXPCEndpoint(namespace, service)
	}
	installedFor := func(service string) (string, error) {
		return bootstrap.IsolatedXPCEndpoint(namespace+"-installed", service)
	}
	options, err := parseRuntimeWithEndpoints(args, io.Discard, endpointFor, installedFor)
	if err != nil {
		t.Fatal(err)
	}
	// The runtime's own program is its operator; a refusal's log line names
	// the caller's proved program beside it.
	if program, err := testProgramPath(); err == nil {
		t.Logf("isolated runtime %s: operator program %s", namespace, program)
	}
	return options, append([]string{"serve", "runtime", "--supervised"}, args...), true
}

// fixtureEndpoint names a runtime fixture endpoint: the isolated XPC name of
// service inside the job, and the stream endpoint for name elsewhere.
func fixtureEndpoint(service, name string) string {
	if endpoint, ok := xpcEndpointFor(service); ok {
		return endpoint
	}
	return listen.Endpoint(name)
}

// overXPC reports whether the fixtures run in the job's XPC namespace.
func overXPC() bool {
	_, ok := xpcEndpointFor("runtime-v1")
	return ok
}

// fixtureServer is the server a fixture client expects at endpoint. Over XPC
// that is this test program running as this user; listeners and clients share
// the launchd job. Other transports name no server.
func fixtureServer(endpoint string) *listen.ServerExpectation {
	if !strings.HasPrefix(endpoint, "xpc:") {
		return nil
	}
	program, err := testProgramPath()
	if err != nil {
		return nil
	}
	return &listen.ServerExpectation{Principal: identity.User{Kind: "posix", UID: os.Getuid(), GID: -1}, Program: program}
}

// fixtureMachine opens the resolver at endpoint, over XPC expecting this test
// program as the server.
func fixtureMachine(t *testing.T, endpoint string) *client.Machine {
	t.Helper()
	server := fixtureServer(endpoint)
	if server == nil {
		return client.New(endpoint)
	}
	return client.NewVerified(endpoint, *server)
}

// runtimeProgramArgs names this test program as the runtime a CLI command
// expects over XPC, where a command verifies the runtime it reaches. Other
// transports need no flag.
func runtimeProgramArgs(t *testing.T) []string {
	t.Helper()
	if !overXPC() {
		return nil
	}
	program := testProgram(t)
	return []string{"--runtime-program", program}
}

// afUnixOnDarwin reports a macOS endpoint on AF_UNIX, where a caller is
// proven to pid at most (ruling 11).
func afUnixOnDarwin(endpoint string) bool {
	return runtime.GOOS == "darwin" && !strings.HasPrefix(endpoint, "xpc:")
}

// assertPIDRefusal checks that a Program right on macOS AF_UNIX is refused
// with the caller proven to pid at most.
func assertPIDRefusal(t *testing.T, err error) {
	t.Helper()
	var proof *identity.ProofError
	if !errors.As(err, &proof) || proof.Got > identity.ProofPID || proof.Want <= identity.ProofPID {
		t.Fatalf("want a refusal with the caller proven to pid at most, got %v", err)
	}
}

// withRuntimeProgram names this test program as the runtime after args'
// --endpoint value when that endpoint is an XPC name, where a command
// verifies the runtime it reaches. Other args, and args that already name a
// runtime program, come back unchanged.
func withRuntimeProgram(t *testing.T, args []string) []string {
	t.Helper()
	for _, arg := range args {
		if arg == "--runtime-program" || strings.HasPrefix(arg, "--runtime-program=") {
			return args
		}
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--endpoint" && strings.HasPrefix(args[i+1], "xpc:") {
			program := testProgram(t)
			out := append(append([]string(nil), args[:i+2]...), "--runtime-program", program)
			return append(out, args[i+2:]...)
		}
	}
	return args
}

// skipWithoutScreenSession skips a test that composes the runtime's rights,
// applications or credentials on macOS outside the oa_xpctest launchd job.
// Program proof on macOS needs XPC, and the job and the login
// keychain need a signed-in screen session of this account.
func skipWithoutScreenSession(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "darwin" && !overXPC() {
		t.Skip("needs a signed-in screen session: program proof on macOS needs XPC (ruling 11)")
	}
}

// skipWithoutProgramProof skips a test whose own listener at endpoint can
// never prove a caller's program, as macOS AF_UNIX proves it to pid at most.
// The same services over XPC are covered by the runtime tests.
func skipWithoutProgramProof(t *testing.T, endpoint string) {
	t.Helper()
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("this endpoint cannot carry Program proof: %v", err)
	}
}
