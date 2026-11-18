package main

import (
	"os"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/models"
)

// A native image provider that serves models@1 routes with no declared
// models, and reading its hosts starts no idle on-demand provider.
func TestLiveModelProviderRoutesWithNoDeclaredModels(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	f := providerFile{Declaration: providerDeclaration{Name: "live-image", Program: program, Endpoint: "private-live-image", Transport: transportNative,
		Contracts: []string{inference.ImageContract, modelsContract}, Resources: []string{"profile:image"}, Activation: wire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[f.Declaration.Name] = s
	s.start()
	defer s.halt()
	hosts := p.nativeInferenceHosts()
	if len(hosts) != 1 || hosts[0].Name != f.Declaration.Name {
		t.Fatalf("a models@1 provider with no declared models has no host: %+v", hosts)
	}
	if activated(s) || s.pid() != 0 {
		t.Fatal("reading the hosts activated an idle provider")
	}
	f.Declaration.Contracts = []string{inference.ImageContract}
	q := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	t2 := newFixtureProviderSupervisor(t, q, f)
	q.supervisors[f.Declaration.Name] = t2
	if hosts := q.nativeInferenceHosts(); len(hosts) != 0 {
		t.Fatalf("a provider with no models and no models@1 has a host: %+v", hosts)
	}
}

// Reading a server's list ends against a server that pages without end: a
// continuing page with no models is refused, and a list longer than the
// router's bound is read only one entry past it.
func TestLiveModelReadEndsOnAnEndlessList(t *testing.T) {
	pages := 0
	empty := func(string, int64) (models.ModelList, error) {
		pages++
		if pages > 2 {
			t.Fatal("kept reading a list whose pages carry no models")
		}
		return models.ModelList{Outcome: models.ModelListOutcomeListed, Models: []models.ServedModel{}, Next: "more", Version: "v"}, nil
	}
	if _, err := readModelPages(empty); err == nil {
		t.Fatal("an endless list of empty pages read as a list")
	}
	endless := func(string, int64) (models.ModelList, error) {
		return models.ModelList{Outcome: models.ModelListOutcomeListed, Models: []models.ServedModel{{Modality: "image", Model: "m"}}, Next: "more", Version: "v"}, nil
	}
	if got, err := readModelPages(endless); err != nil || len(got) != liveModelBound+1 {
		t.Fatalf("an endless list read %d entries, %v", len(got), err)
	}
}
