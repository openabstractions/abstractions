package main

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// A caller that places an installation declaration and asks for a pass gets
// one that registers it, even while the startup host adoption holds every
// registry writer: the pass waits for the adoption and registers after it.
func TestInstallationPassRegistersAfterHostAdoption(t *testing.T) {
	_, directory, program, dir := newStandingInstallation(t)
	providers := directory.hostBindingOwner.Load()
	bindings := providers.hostBindings
	// A pass the fixture's start requested holds the adoption lock and takes
	// the binding state's lock; it ends before the test holds that lock.
	if err := providers.installationDiscovery.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	// The startup adoption owns the binding state's lock while it holds the
	// writers, and no refresh publishes a view meanwhile.
	bindings.mu.Lock()
	unlock := sync.OnceFunc(bindings.mu.Unlock)
	t.Cleanup(unlock)
	published := bindings.current.Load()
	held := &hostBindingPublication{adopting: true, pending: published.pending, write: published.write}
	if !bindings.swapCurrent(published, held) {
		t.Fatal("the host state changed under the test")
	}
	waiting := make(chan struct{}, 1)
	hostAdoptionWaiting = func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { hostAdoptionWaiting = nil })
	bundled := t.TempDir()
	writeBundledDeclaration(t, bundled, product.ModelHost, filepath.Base(program), "modelhost", []string{"serve"})
	trustedpathtest.PlaceInto(t, dir, bundled)
	done := make(chan error, 1)
	go func() { done <- providers.installationDiscovery.Load().RequestAndWait() }()
	select {
	case err := <-done:
		bindings.swapCurrent(held, published)
		unlock()
		t.Fatalf("the requested pass returned while the host adoption held the registry: %v; saved: %v", err, standingRegistered(t, directory))
	case <-waiting:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if !bindings.swapCurrent(held, published) {
		t.Fatal("the host state changed under the test")
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if !standingRegistered(t, directory) {
		t.Fatal("the pass after the host adoption did not register the installation's declaration")
	}
}

func standingRegistered(t *testing.T, directory *applicationDirectory) bool {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	rows, _, _, err := directory.programProviderSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(rows, func(row providerFile) bool {
		return row.Declaration.Name == product.ModelHost && row.Source == declarationSourceInstallation
	})
}
