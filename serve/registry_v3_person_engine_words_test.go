package main

import (
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The person's engine words after the package's own arguments are the
// person's setting; every other change of an installed package's facet stays
// a change of the package.
func TestPersonEngineWordsAreTheOnlyWordsLeftOut(t *testing.T) {
	program := filepath.Join(t.TempDir(), "package", "provider.exe")
	base := registration.ProviderFacet{Name: "chat", Endpoint: "chat", Arguments: []string{"serve", "--endpoint", "{endpoint}", "--engine-arg=--jinja"},
		Services: []string{"abstraction.inference/chat@1"}}
	spec := func(change func(*registration.ProviderFacet), program string) registration.RegistrationSpec {
		f := cloneProviderFacet(base)
		change(&f)
		return registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{f}}
	}
	words := func(args ...string) func(*registration.ProviderFacet) {
		return func(f *registration.ProviderFacet) { f.Arguments = args }
	}
	before := spec(func(*registration.ProviderFacet) {}, program)
	for _, c := range []struct {
		name   string
		change func(*registration.ProviderFacet)
		other  string
		same   bool
	}{
		{"the person adds words", words("serve", "--endpoint", "{endpoint}", "--engine-arg=--jinja", "--engine-arg=--ctx-size", "--engine-arg=8192"), "", true},
		{"a package argument changes", words("serve", "--endpoint", "other", "--engine-arg=--jinja", "--engine-arg=--ctx-size"), "", false},
		{"the package's words change order", words("serve", "--engine-arg=--jinja", "--endpoint", "{endpoint}"), "", false},
		{"a word stands before the package's words", words("serve", "--engine-arg=--ctx-size", "--endpoint", "{endpoint}", "--engine-arg=--jinja"), "", false},
		{"a word in two parts", words("serve", "--endpoint", "{endpoint}", "--engine-arg=--jinja", "--engine-arg", "--ctx-size"), "", false},
		{"the endpoint changes", func(f *registration.ProviderFacet) { f.Endpoint = "other" }, "", false},
		{"the contracts change", func(f *registration.ProviderFacet) { f.Services = []string{"abstraction.inference/embed@1"} }, "", false},
		{"the profiles change", func(f *registration.ProviderFacet) { f.Resources = []string{"profile:chat"} }, "", false},
		{"the program changes", func(*registration.ProviderFacet) {}, filepath.Join(t.TempDir(), "other.exe"), false},
	} {
		changedProgram := program
		if c.other != "" {
			changedProgram = c.other
		}
		if got := onlyHostedModelsDiffer(before, spec(c.change, changedProgram)); got != c.same {
			t.Errorf("%s: only hosted models differ = %v, want %v", c.name, got, c.same)
		}
	}
}
