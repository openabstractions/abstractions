//go:build oa_identitytest && windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// A PC without an integration package: no machine integration folder holds
// a catalogue name, and an image that claims one registers nothing, with
// no question, through the registry's production trust check.
func TestCatalogueNameRefusedWithoutItsPackage(t *testing.T) {
	r := newProtectedRun(t)
	for _, e := range integrations.All() {
		program := r.place(t, t.TempDir(), e.Name, "helper.exe", e.Application, false)
		if out := r.registerOwn(program); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "protected_name" {
			t.Fatalf("%s took %s without its package: %+v", program, e.Application, out)
		}
		r.name = e.Application
		if _, _, ok := r.entry(); ok {
			t.Fatalf("%s is registered without its package", e.Application)
		}
	}
	if r.asked.Load() != 0 {
		t.Fatalf("questions %d; want none", r.asked.Load())
	}
}

// When the package leaves, its registration goes and the catalogue name
// stays protected: another image is refused it, and the package's image
// placed again takes it.
func TestCatalogueNameWaitsForItsPackageAfterRemoval(t *testing.T) {
	r := newProtectedRun(t)
	const name = "oa-opencode-integration"
	if _, ok := integrations.Named("opencode"); !ok {
		t.Fatal("the catalogue lists no opencode entry")
	}
	place := func() string { return r.place(t, r.machineRoot, name, name+".exe", name, false) }
	program := place()
	r.d.discoverIntegrations(r.ctx)
	r.name = name
	if _, f, ok := r.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, program) {
		t.Fatalf("the package did not register: %v %+v\n%s", ok, f.Source, r.logged.String())
	}
	if err := os.RemoveAll(filepath.Join(r.machineRoot, name)); err != nil {
		t.Fatal(err)
	}
	r.d.discoverIntegrations(r.ctx)
	if _, _, ok := r.entry(); ok {
		t.Fatal("the removed package stayed registered")
	}
	if !protectedName(name) {
		t.Fatalf("%s is no longer protected after its package left", name)
	}
	stranger := r.place(t, t.TempDir(), "elsewhere", "helper.exe", name, true)
	if out := r.registerOwn(stranger); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "protected_name" {
		t.Fatalf("another image took %s after its package left: %+v", name, out)
	}
	again := place()
	r.d.discoverIntegrations(r.ctx)
	if _, f, ok := r.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, again) {
		t.Fatalf("the package placed again did not take its name: %v %+v\n%s", ok, f.Source, r.logged.String())
	}
}
