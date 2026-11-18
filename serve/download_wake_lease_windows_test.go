package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
	resclient "github.com/openabstractions/abstraction-resource/go/client"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// awakeClientEnv turns the test binary into a second process of the runtime
// image that asks the resource table it names for the awake resource in its
// own name, and prints the outcome.
const awakeClientEnv = "OA_TEST_AWAKE_CLIENT"

func awakeClientMain(endpoint string) int {
	table := resclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint})
	got, err := table.Acquire(resourceservice.ResourceAwake, 1, 0)
	if err != nil {
		fmt.Println("error", err)
		return 0
	}
	fmt.Println(int(got.Outcome))
	return 0
}

// A runtime-image process other than the serving runtime asking for awake
// in its own name is refused: the installation's awake rule stands only for
// the serving runner's delegated hold of an admitted download.
func TestRuntimeImageAwakeStaysServingOnly(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options := startAwakeRuntime(t)
	endpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), awakeClientEnv+"="+endpoint)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("awake client: %v: %s", err, out)
	}
	want := fmt.Sprint(int(resclient.AcquireOutcomeNotPermitted))
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("a second runtime-image process acquiring awake: outcome %q, want %s (not permitted)", got, want)
	}
}
