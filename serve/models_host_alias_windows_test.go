//go:build windows

package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// TestModelsHostAsBindsTheManifestIDInThePackage hosts a GGUF the store keeps
// under its digest file name, with --as. The installed engine package's
// recipe binds the manifest id the inventory lists, so the person's name
// stays joined to the held object; models hosts lists the name and no digest;
// models unhost by the file name removes it.
func TestModelsHostAsBindsTheManifestIDInThePackage(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	const alias = "qwen3.6-35b-a3b"
	pkg, options := installInventedPackage(t)
	source := copyTestBinary(t, "oa-fixture-inventory")
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	name := fmt.Sprintf("gguf-source-%d", time.Now().UnixNano()%1_000_000_000)
	if out, err := runProvider(t, append([]string{"add", name, "--program", source, "--provider-endpoint", name,
		"--contract", storageInventorySource, "--store", ggufFixtureStore,
		"--arg", providerFixtureArg, "--arg", "inventory-gguf", "--arg", providerEndpointToken, "--arg", t.TempDir()}, endpoint...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	eventually(t, 60*time.Second, "the source's store being accepted", func() bool {
		return len(providerStates(t, endpoint)[name].Accepted) > 0
	})
	if granted, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", inventoryReadAction,
		"--resource", storageservice.InventoryResource, "--endpoint", options.endpoint); err != nil || granted.Outcome != "applied" {
		t.Fatalf("grant inventory read: %+v %v", granted, err)
	}

	var out, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append([]string{ggufFixtureStore + "/" + ggufFixtureFile, "--as", alias}, endpoint...), &out, &diagnostics); err != nil {
		t.Fatalf("models host: %v\n%s%s", err, out.String(), diagnostics.String())
	}
	facet := inventedFacet(t, options.endpoint, pkg.program)
	// The runtime's pass may already host the file under its catalogue
	// name; the person's name is a second name for the same object.
	at := slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == alias })
	if at < 0 || len(facet.Recipes[at].Objects) == 0 ||
		facet.Recipes[at].Objects[0].Store != ggufFixtureStore || facet.Recipes[at].Objects[0].Object != ggufFixtureID {
		t.Fatalf("recipes %+v, want %s bound to %s/%s", facet.Recipes, alias, ggufFixtureStore, ggufFixtureID)
	}

	var listing bytes.Buffer
	if err := modelsHostCommand("models hosts", endpoint, &listing, &diagnostics); err != nil {
		t.Fatalf("models hosts: %v\n%s", err, diagnostics.String())
	}
	if !strings.Contains(listing.String(), alias) || strings.Contains(listing.String(), ggufFixtureDigest) {
		t.Fatalf("models hosts lists:\n%s", listing.String())
	}

	if err := modelsHostCommand("models unhost", append(slices.Clone(endpoint), ggufFixtureStore+"/"+ggufFixtureFile), &out, &diagnostics); err != nil {
		t.Fatalf("models unhost by file name: %v\n%s", err, diagnostics.String())
	}
	if after := inventedFacet(t, options.endpoint, pkg.program); len(after.Recipes) != 0 || len(after.Models) != 0 {
		t.Fatalf("after models unhost: %+v", after)
	}
}
