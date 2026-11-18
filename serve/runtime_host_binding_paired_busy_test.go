package main

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// A host edit publishes the host binding view while paired discovery is
// busy. Paired hosts are their own listing; a failed read of them leaves the
// local declarations, and the binding view built from them, complete.
func TestHostEditPublishesWhilePairedDiscoveryIsBusy(t *testing.T) {
	skipWithoutScreenSession(t)
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, nil)
	t.Cleanup(func() { declarationEnv = saved })
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile), `{"declared":true}`)
	rightsState, err := composeRights(options)
	closeRightsAtCleanup(t, rightsState)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reports []string
	report := func(err error) {
		mu.Lock()
		reports = append(reports, err.Error())
		mu.Unlock()
	}
	credentials, err := composeCredentials(options, rightsState, report)
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.close()
	runtime, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	if _, err := runtime.providers.adoptHostsBeforeReady(ctx, report); err != nil {
		t.Fatal(err)
	}
	bindings := runtime.providers.hostBindings
	if !bindings.current.Load().hostRightsReady() {
		t.Fatal("the startup view did not publish")
	}
	runtime.providers.setPairedHosts(func() ([]*router.Host, error) { return nil, errPairingBusy })

	declarer := testProgram(t)
	_, revision, err := runtime.providers.read()
	if err != nil {
		t.Fatal(err)
	}
	const name = "paired-busy-host"
	entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	if added := runtime.providers.add(revision, newHostFile(entry, declarer)); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("host edit: %+v", added)
	}
	for {
		changed := bindings.hostBindingChanged()
		if binding, known := bindings.currentHostBinding(name); known && binding != "" {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("the host edit left the binding view unpublished; reports:\n%s", strings.Join(reports, "\n"))
		}
	}
}
