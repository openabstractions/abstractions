package llamacpp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	"github.com/openabstractions/abstraction-provider-modelhost/go/host"
)

// packageDeclaration is the package's declaration.json: the modelhost facet
// as `models host` writes it, with the program relative to the package root,
// the leading words alone and no model. The person's words follow these in
// the registration.
func packageDeclaration(t *testing.T) []byte {
	t.Helper()
	facet := registration.ProviderFacet{Name: declaration.ProviderName, Arguments: []string{"serve", "--endpoint", "{endpoint}"},
		Endpoint: declaration.ProviderName, Activation: registration.ActivationOnDemand, Resources: []string{host.DefaultResource},
		Services:   []string{inference.Contract, inference.PreloadContract, inference.EmbedContract},
		Guarantees: []string{inference.GuaranteeLocalOnly}}
	spec, err := declaration.Build("llamacpp-provider.exe", facet, "llama-server", nil)
	if err != nil {
		t.Fatal(err)
	}
	return registration.EncodeRegistrationSpec(&spec)
}

// The package's declaration.json is the modelhost facet the model host
// declares, and names the chat config keys, so model_context and Faster
// replies keep their designation. OA_WRITE_DECLARATION=1 writes it.
func TestPackageDeclarationIsTheModelHostFacet(t *testing.T) {
	want := packageDeclaration(t)
	path := filepath.Join("manifest", "declaration.json")
	if os.Getenv("OA_WRITE_DECLARATION") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the modelhost facet; run with OA_WRITE_DECLARATION=1:\n%s", path, want)
	}
	spec, err := registration.DecodeRegistrationSpec(got)
	if err != nil {
		t.Fatal(err)
	}
	keys := spec.Providers[0].ConfigKeys
	for _, key := range declaration.ChatConfigKeys() {
		if !bytes.Contains(got, []byte(key)) {
			t.Fatalf("the declaration names config keys %v, without %s", keys, key)
		}
	}
}
