//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

func TestPictureCatalogueRepairRecoversOnRuntimeRestart(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	monitor := privateInput(t, "..", "monitor")
	person := t.TempDir()
	if err := personfolders.Under(person, t.Setenv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OA_TEST_PERSON", person)
	setup, err := layout.SetupConfig()
	if err != nil || !identity.Inside(setup, person) {
		t.Fatalf("Setup must use the test account folder: %v", err)
	}
	config := filepath.Join(setup, "picture-store", "inventoryd.json")
	writeStateFile(t, config, "{")
	// The runtime accepts oa-picture only from Setup's operator facet on the
	// installation's own inventoryd, so the built provider sits there.
	tools, _ := newInstallationDir(t)
	program := filepath.Join(tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	if err := os.Rename(buildLocalStoresInventoryd(t), program); err != nil {
		t.Fatal(err)
	}

	options, _ := isolatedRuntime(t)
	stop := startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	const name, store = "oa-setup-picture", "oa-picture"
	if out, err := runProvider(t, append([]string{"add", name,
		"--program", program, "--provider-endpoint", "oa_setup_picture",
		"--contract", storageInventorySource, "--store", store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken,
		"--arg", "--config", "--arg", config, "--arg", "--config-roots-only"}, endpoint...)...); err != nil {
		t.Fatalf("declare picture inventory: %v\n%s", err, out)
	}
	var refused wire.DeclarationState
	eventually(t, runtimeWait, "inventoryd exhausting its start attempts on the invalid catalogue", func() bool {
		refused = providerStates(t, endpoint)[name]
		return refused.Readiness == wire.DeclarationReadinessNotReady &&
			strings.HasPrefix(refused.Why, "start_failed:exited:exit status 2: inventoryd serve: configuration:")
	})

	if grant, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", inventoryReadAction,
		"--resource", storageservice.InventoryResource, "--endpoint", options.endpoint); err != nil || grant.Outcome != "applied" {
		t.Fatalf("grant fixture inventory read: %+v %v", grant, err)
	}
	// Setup owns the writer in a different module. Its test child inherits
	// this account folder and uses the same file-only preparation as Presenter.
	repair := exec.CommandContext(t.Context(), "go", "-C", monitor, "test", "-count=1",
		"-run", "^TestRepairPictureCatalogueForRuntimeRestart$", "./internal/setup")
	repair.Env = append(os.Environ(), "OA_TEST_REPAIR_PICTURE_CATALOGUE="+config)
	if out, err := repair.CombinedOutput(); err != nil {
		t.Fatalf("Setup repair: %v\n%s", err, out)
	}
	checkDeclaration := func(state wire.DeclarationState) {
		t.Helper()
		if state.DeclaredUnixMs != refused.DeclaredUnixMs || state.DeclaredBy != refused.DeclaredBy ||
			!reflect.DeepEqual(state.Declaration, refused.Declaration) {
			t.Fatalf("the picture registration changed after file-only repair: %+v", state)
		}
	}
	readback := providerStates(t, endpoint)[name]
	checkDeclaration(readback)
	t.Logf("picture source before restarting the runtime: %s", readback.Readiness)

	stop()
	startInferenceRuntime(t, options)
	var ready wire.DeclarationState
	eventually(t, runtimeWait, "the same picture source accepting the repaired catalogue on runtime start", func() bool {
		ready = providerStates(t, endpoint)[name]
		return ready.Readiness == wire.DeclarationReadinessReady && slices.Equal(ready.Accepted, []string{"store:" + store})
	})
	checkDeclaration(ready)

	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := inventory.WithContext(ctx).ListStore(store, "", 64)
	if err != nil || len(page.Stores) != 1 || page.Stores[0].Name != store || !page.Stores[0].Present || len(page.Stores[0].Errors) != 0 {
		t.Fatalf("restarted runtime did not serve the repaired picture store: %+v %v", page, err)
	}
}
