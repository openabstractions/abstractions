//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// damageReporterEnv turns the test binary into a provider program sending
// one damage report: the value is the endpoint, the digest and the target,
// separated by newlines. It prints the outcome.
const damageReporterEnv = "OA_TEST_DAMAGE_REPORTER"

func damageReporterMain(spec string) int {
	parts := strings.SplitN(spec, "\n", 3)
	if len(parts) != 3 {
		fmt.Fprintln(os.Stderr, "damage reporter: endpoint, digest and target")
		return 2
	}
	ctx := context.Background()
	inventory, err := client.New(parts[0]).ResolveStorageInventory(ctx, client.Requirements{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	report, err := inventory.WithContext(ctx).ReportDamage(parts[1], parts[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(report.Outcome.String())
	return 0
}

// A provider program that holds no inventory.read or content.read rule
// reports damage on a digest its own recipe names and reads accepted. A
// file present in the store that no recipe of its names, and an absent
// digest, both read not_found.
func TestProviderReportsDamageOnItsOwnRecipe(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	person := t.TempDir()
	if err := personfolders.Under(person, t.Setenv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OA_TEST_PERSON", person)
	// inventoryd hashes every file of the machine's ASUS stores under
	// ProgramData before the fixture's; the test's ProgramData holds none.
	t.Setenv("ProgramData", filepath.Join(person, "ProgramData"))
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	digestOf := func(name string) (string, string) {
		body := append(ggufHeader(map[string]string{"general.architecture": "llama", "general.name": name}), bytes.Repeat([]byte(name[:1]), 4096)...)
		writeStateFile(t, filepath.Join(home, ".lmstudio", "models", "fixture", name, name+".gguf"), string(body))
		sum := sha256.Sum256(body)
		return "sha256:" + hex.EncodeToString(sum[:]), name + ".gguf"
	}
	ours, oursFile := digestOf("ours")
	other, otherFile := digestOf("other")

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	const name, store = "damage-local-stores", "lmstudio"
	if out, err := runProvider(t, append([]string{"add", name, "--program", buildLocalStoresInventoryd(t),
		"--provider-endpoint", "damage_local_stores", "--contract", storageInventorySource, "--store", store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken}, endpoint...)...); err != nil {
		t.Fatalf("declare inventoryd: %v\n%s", err, out)
	}
	eventuallyInTest(t, "inventoryd accepted for the LM Studio store", func() bool {
		state := providerStates(t, endpoint)[name]
		return state.Readiness == wire.DeclarationReadinessReady && slices.Equal(state.Accepted, []string{"store:" + store})
	})

	// The test program reads the store to learn both files' digests in it;
	// the provider below holds no rule.
	// content.read decides per digest: a listing shows a hashed file to a
	// caller that may read its digest.
	for _, rule := range [][2]string{{inventoryReadAction, storageservice.InventoryResource}, {contentReadAction, ours}, {contentReadAction, other}} {
		if reply, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", rule[0],
			"--resource", rule[1], "--endpoint", options.endpoint); err != nil || reply.Outcome != "applied" {
			t.Fatalf("grant %s on %s: %+v %v", rule[0], rule[1], reply, err)
		}
	}
	ctx := t.Context()
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	eventuallyInTest(t, "both fixture models listed", func() bool {
		page, err := inventory.WithContext(ctx).ListStore(store, "", 64)
		if err != nil {
			return false
		}
		for _, m := range page.Manifests {
			for _, e := range m.Manifest.Entries {
				ids[filepath.Base(filepath.FromSlash(e.Locator))] = m.Manifest.ID
			}
		}
		return ids[oursFile] != "" && ids[otherFile] != ""
	})
	for file, digest := range map[string]string{oursFile: ours, otherFile: other} {
		eventuallyInTest(t, file+" hashed and found by its digest", func() bool {
			//unchecked: Holders only asks for the hash; Find below answers whether it ran
			_, _ = inventory.WithContext(ctx).Holders(ids[file])
			page, err := inventory.WithContext(ctx).Find(digest)
			return err == nil && page.Outcome == content.InventoryOutcomePage && len(page.Manifests) > 0
		})
	}

	self := testProgram(t)
	provider := filepath.Join(t.TempDir(), "damage-provider.exe")
	copyFile(t, self, provider)
	const providerName = "damage-provider"
	if out, err := runProvider(t, append([]string{"add", providerName, "--program", provider, "--provider-endpoint", "damage_provider",
		"--contract", contentReaderContract, "--arg", "-test.run=^$"}, endpoint...)...); err != nil {
		t.Fatalf("declare the provider: %v\n%s", err, out)
	}
	registry, err := client.New(options.endpoint).ResolveRegistryV3(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	records, err := readAllRegistrations(ctx, registryV3Editor{registry})
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(records, func(r registration.Registration) bool {
		return identity.SamePathName(r.Spec.Program, provider) && len(r.Spec.Providers) == 1
	})
	if at < 0 {
		t.Fatalf("no registration of %s", provider)
	}
	spec := records[at].Spec
	facet := &spec.Providers[0]
	facet.Engines = append(facet.Engines, registration.EngineFact{ID: "fixture-engine", Name: "Fixture Engine"})
	facet.Services = append(facet.Services, profileContracts["chat"])
	facet.Models = append(facet.Models, registration.ScopedModel{Modality: "chat", Model: "ours"})
	facet.Recipes = append(facet.Recipes, registration.ModelRecipe{Model: "ours", Engine: "fixture-engine", Modalities: []string{"chat"},
		Objects: []registration.RecipeObject{{Role: "model", Digest: ours}}})
	if change, err := (registryV3Editor{registry}).Replace(ctx, records[at].Revision, spec); err != nil || change.Outcome != registration.OutcomeApplied {
		t.Fatalf("writing the provider's recipe: %+v %v", change, err)
	}

	reportAs := func(program, digest string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, "-test.run=^$")
		cmd.Env = append(os.Environ(), damageReporterEnv+"="+options.endpoint+"\n"+digest+"\n")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("damage reporter on %s: %v: %s", digest, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	report := func(digest string) string { return reportAs(provider, digest) }
	if got := report(ours); got != content.DamageReportOutcomeAccepted.String() {
		t.Fatalf("the provider's report on its own recipe's digest read %s, want accepted", got)
	}
	if got := report(other); got != content.DamageReportOutcomeNotFound.String() {
		t.Fatalf("the provider's report on a present file outside its recipes read %s, want not_found", got)
	}
	absent := sha256.Sum256([]byte("absent"))
	if got := report("sha256:" + hex.EncodeToString(absent[:])); got != content.DamageReportOutcomeNotFound.String() {
		t.Fatalf("the provider's report on an absent digest read %s, want not_found", got)
	}

	// The supervised residency reports on the recipe objects of the
	// providers it lends to, and on nothing else.
	residency := filepath.Join(t.TempDir(), residencyProgram+".exe")
	copyFile(t, self, residency)
	if out, err := runProvider(t, append([]string{"add", residencyName, "--program", residency, "--provider-endpoint", "damage_residency",
		"--contract", storageLoan, "--arg", "-test.run=^$", "--arg", argBorrower, "--arg", provider}, endpoint...)...); err != nil {
		t.Fatalf("declare the residency: %v\n%s", err, out)
	}
	if got := reportAs(residency, ours); got != content.DamageReportOutcomeAccepted.String() {
		t.Fatalf("the residency's report on its borrower's recipe digest read %s, want accepted", got)
	}
	if got := reportAs(residency, other); got != content.DamageReportOutcomeNotFound.String() {
		t.Fatalf("the residency's report on a file outside its borrowers' recipes read %s, want not_found", got)
	}
}
