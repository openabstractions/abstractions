package setup

import (
	"runtime"
	"sync/atomic"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
)

// The oa_xpctest build (xpc_hook_test.go) replaces these with xpctest's: on
// macOS the tests then run inside a launchd job that owns two isolated XPC
// namespaces. Other builds run in place on the stream transport.
var (
	xpcMain              = func(run func() int) int { return run() }
	xpcEndpointFor       = func(string) (string, bool) { return "", false }
	xpcSecondEndpointFor = func(string) (string, bool) { return "", false }
)

// overXPC reports whether the fixtures run in the job's XPC namespace.
func overXPC() bool {
	_, ok := xpcEndpointFor("runtime-v1")
	return ok
}

// skipWithoutProgramProof skips a test that needs Program proof on macOS
// outside the job's XPC namespace (ruling 11), giving why.
func skipWithoutProgramProof(t *testing.T, why string) {
	t.Helper()
	if runtime.GOOS == "darwin" && !overXPC() {
		t.Skip(why)
	}
}

var xpcRuntimeSerial atomic.Uint32

// onFixtureNamespace moves every endpoint o names onto the job's isolated
// XPC names. Consecutive fixture runtimes take the two namespaces in turn,
// so a runtime never listens on a name the one before it has just closed.
// Off XPC o keeps its stream endpoints.
func onFixtureNamespace(t *testing.T, o *host.Options) {
	t.Helper()
	if !overXPC() {
		return
	}
	at := xpcEndpointFor
	if xpcRuntimeSerial.Add(1)%2 == 0 {
		at = xpcSecondEndpointFor
	}
	for _, field := range []struct {
		endpoint *string
		service  string
	}{
		{&o.Endpoint, "runtime-v1"}, {&o.LogEndpoint, "logging-v1"}, {&o.ConfigEndpoint, "config-v1"},
		{&o.JobEndpoint, "job-acceptance-v1"}, {&o.RouterEndpoint, "router-v1"}, {&o.ModelEndpoint, "model-v1"},
		{&o.StorageEndpoint, "storage-content-v1"}, {&o.QuestionEndpoint, "asks-application-v1"},
		{&o.RightsEndpoint, "rights-authorization-v1"}, {&o.CredentialsEndpoint, "credentials-v1"},
		{&o.InferenceEndpoint, "inference-v1"}, {&o.InferenceRemoteEndpoint, "inference-remote-v1"},
		{&o.RegistryEndpoint, "registry-v1"}, {&o.ApplicationsEndpoint, "applications-v1"},
		{&o.ResourceTableEndpoint, "resource-table-v1"}, {&o.LendingEndpoint, "lend-v1"},
	} {
		if *field.endpoint == "" {
			continue
		}
		endpoint, ok := at(field.service)
		if !ok {
			t.Fatalf("no isolated XPC name for %s", field.service)
		}
		*field.endpoint = endpoint
	}
}
