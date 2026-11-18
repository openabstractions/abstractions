package main

import (
	"fmt"
	"os/exec"
	"sync"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// addPairingRig is a started runtime with the listed-provider fixture and the
// runtime's own pairing owner.
type addPairingRig struct {
	options runtimeFlags
	program string
	pairing *runtimePairing
}

func newAddPairingRig(t *testing.T) *addPairingRig {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	rig := &addPairingRig{program: copyTestBinary(t, "oa-listed-provider")}
	var mu sync.Mutex
	pairingComposed = func(p *runtimePairing) { mu.Lock(); rig.pairing = p; mu.Unlock() }
	t.Cleanup(func() { pairingComposed = func(*runtimePairing) {} })
	rig.options, _ = isolatedRuntime(t)
	startInferenceRuntime(t, rig.options)
	mu.Lock()
	defer mu.Unlock()
	if rig.pairing == nil {
		t.Fatal("the runtime made no pairing owner")
	}
	return rig
}

// fixture starts one chat provider and returns its declaration and endpoint
// names.
func (rig *addPairingRig) fixture(t *testing.T) (string, string) {
	t.Helper()
	name, endpointName := rig.names()
	rig.listen(t, endpointName)
	return name, endpointName
}

func (rig *addPairingRig) names() (string, string) {
	name := fmt.Sprintf("listed-%d", time.Now().UnixNano()%1_000_000_000)
	return name, name + ".v1_test"
}

// listen starts the chat provider at endpointName.
func (rig *addPairingRig) listen(t *testing.T, endpointName string) {
	t.Helper()
	chat := exec.Command(rig.program, providerFixtureArg, "chat", mustProviderEndpoint(t, endpointName), t.TempDir())
	if err := chat.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { chat.Process.Kill(); chat.Wait() })
	eventually(t, 10*time.Second, "the provider listening", func() bool { return answers(t, endpointName) })
}

// awaitReady waits until each named engine reads ready, as the list shows
// it, then for the projection a model request waits for.
func (rig *addPairingRig) awaitReady(t *testing.T, names ...string) {
	t.Helper()
	endpoint := []string{"--endpoint", rig.options.endpoint, "--timeout", testWaitFlag(t)}
	for _, name := range names {
		eventually(t, 10*time.Second, name+" reading ready", func() bool {
			return providerStates(t, endpoint)[name].Readiness == fwire.DeclarationReadinessReady
		})
	}
	if _, err := rig.pairing.services.providers.awaitProjection(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (rig *addPairingRig) add(t *testing.T, name, endpointName string) (string, error) {
	return runProvider(t, "add", name, "--program", rig.program, "--provider-endpoint", endpointName, "--contract", inference.Contract,
		"--activate", "attach", "--profiles", "chat", "--endpoint", rig.options.endpoint, "--timeout", testWaitFlag(t))
}

// An engine add waits for a pairing reader that holds the state, and ends
// applied once the reader lets go; the engine is listed and reads ready.
func TestAnEngineAddWaitsForASlowPairingReaderAndEnds(t *testing.T) {
	rig := newAddPairingRig(t)
	name, endpointName := rig.fixture(t)
	state := rig.pairing.state
	state.mu.Lock()
	go func() {
		awaitGoroutineIn(t, "(*pairingStateLock).lockContext")
		state.mu.Unlock()
	}()
	if out, err := rig.add(t, name, endpointName); err != nil {
		t.Fatalf("provider add beside a slow pairing reader: %v\n%s", err, out)
	}
	endpoint := []string{"--endpoint", rig.options.endpoint, "--timeout", testWaitFlag(t)}
	if _, ok := providerStates(t, endpoint)[name]; !ok {
		t.Fatal("the added engine is not listed")
	}
	rig.awaitReady(t, name)
}

// Two engine adds at once both end applied and both engines read ready.
func TestTwoEngineAddsAtOnceBothApplyAndReadReady(t *testing.T) {
	rig := newAddPairingRig(t)
	first, firstEndpoint := rig.fixture(t)
	second, secondEndpoint := rig.fixture(t)
	errs := make(chan error, 2)
	for _, p := range [][2]string{{first, firstEndpoint}, {second, secondEndpoint}} {
		go func() {
			out, err := rig.add(t, p[0], p[1])
			if err != nil {
				err = fmt.Errorf("provider add %s: %w\n%s", p[0], err, out)
			}
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	rig.awaitReady(t, first, second)
}
