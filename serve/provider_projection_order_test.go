package main

import (
	"fmt"
	"os"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

func TestProviderProjectionVisitsEachSupervisorOnce(t *testing.T) {
	for _, test := range []struct {
		name    string
		replace int
		remove  bool
	}{
		{name: "one replacement after removal", replace: 1},
		{name: "five replacements after removal", replace: 5},
		{name: "replacement and removal together", replace: 1, remove: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, err := openFixtureProviders(t, t.TempDir(), false, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
			program, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			initial := make([]providerFile, 6)
			for i := range initial {
				name := fmt.Sprintf("projection-order-%d", i)
				initial[i] = providerFile{Version: providerFileVersion, Generation: "before", Source: declarationSourceProduct,
					Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name,
						Transport: transportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
						Arguments: []string{providerEndpointToken}}}
			}
			selected := slices.Clone(initial[1:])
			for i := range test.replace {
				selected[i].Generation = "after"
			}
			if test.remove {
				selected = selected[:len(selected)-1]
			}
			var failures int
			for attempt := range 64 {
				// Use a fresh map on every attempt and let the real projection
				// produce the earlier removal before replacing any bindings.
				p.supervisors = make(map[string]*providerSupervisor)
				projectProviderFiles(t, p, initial)
				projectProviderFiles(t, p, initial[1:])
				projectProviderFiles(t, p, selected)
				if err := checkProjectedProviderFiles(p, selected); err != nil {
					if failures == 0 {
						t.Logf("first lost binding at projection %d: %v", attempt, err)
					}
					failures++
				}
			}
			if failures != 0 {
				t.Fatalf("%d of 64 projections lost a selected binding", failures)
			}
		})
	}
}

func projectProviderFiles(t *testing.T, p *runtimeProviders, files []providerFile) {
	t.Helper()
	p.productsMu.Lock()
	p.product, p.productHas = files, true
	p.productsMu.Unlock()
	if err := p.refreshProgramRegistrationsChecked(); err != nil {
		t.Fatal(err)
	}
}

func checkProjectedProviderFiles(p *runtimeProviders, selected []providerFile) error {
	for _, file := range selected {
		s := p.supervisors[file.Declaration.Name]
		if s == nil || s.file.bindingID() != file.bindingID() {
			return fmt.Errorf("missing selected binding %s", file.bindingID())
		}
	}
	if len(p.supervisors) != len(selected) || len(p.retiring) != 0 {
		return fmt.Errorf("wanted %d bindings, got %d current and %d retiring",
			len(selected), len(p.supervisors), len(p.retiring))
	}
	return nil
}
