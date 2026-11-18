package main

import (
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// TestAChat3ProviderDeclaresChatModels registers a provider that serves
// chat@3 alone with a chat model, as an engine package's provider does, and
// refuses a chat model from a provider that serves no chat contract.
func TestAChat3ProviderDeclaresChatModels(t *testing.T) {
	program := filepath.Join(t.TempDir(), "provider.exe")
	spec := func(services ...string) registration.RegistrationSpec {
		return registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{{
			Name: "engine-template", Arguments: []string{"serve-package", "--endpoint", "{endpoint}"}, Endpoint: "engine-template",
			Services: services, Activation: registration.ActivationOnDemand,
			Models: []registration.ScopedModel{{Modality: "chat", Model: "engine-template"}},
		}}}
	}
	if reason := registrationSpecValid(spec("abstraction.inference/chat@3", "abstraction.inference/speech@1")); reason != "" {
		t.Errorf("chat@3 alone with a chat model: %s", reason)
	}
	if reason := registrationSpecValid(spec("abstraction.inference/speech@1")); reason != "provider:models" {
		t.Errorf("no chat contract with a chat model: %q, want provider:models", reason)
	}
}
