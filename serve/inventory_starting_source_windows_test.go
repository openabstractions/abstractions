//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// Find and ListStore that meet a declared inventory source while it starts
// wait for that source: once it is ready, the model in its store is found.
// A read whose deadline ends first answers unavailable. A declaration
// replaced during the wait is read under its name, and a source removed
// during the wait holds nothing.
func TestInventoryFindWaitsForAStartingSource(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	within := runtimeWait
	if deadline, ok := t.Deadline(); ok {
		within = time.Until(deadline) / 2
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}

	body := []byte("model bytes already on this PC")
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	for _, grant := range [][]string{{inventoryReadAction, storageservice.InventoryResource}, {contentReadAction, digest}} {
		if reply, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", grant[0],
			"--resource", grant[1], "--endpoint", options.endpoint); err != nil || reply.Outcome != "applied" {
			t.Fatalf("grant %s: %+v %v", grant[0], reply, err)
		}
	}
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	program := copyTestBinary(t, "oa-fixture-late")
	// declare declares name over a new folder holding the model; its source
	// stays starting until the folder's ready file is written.
	declare := func(name string) string {
		t.Helper()
		folder := t.TempDir()
		if err := os.WriteFile(filepath.Join(folder, "model.gguf"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "pin"), []byte(fmt.Sprintf("%s %d\n", digest, len(body))), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := runProvider(t, append([]string{"add", name, "--program", program, "--provider-endpoint", name,
			"--contract", storageInventorySource, "--store", heldFixtureStore,
			"--arg", providerFixtureArg, "--arg", "inventory-held-late", "--arg", providerEndpointToken, "--arg", folder}, endpoint...)...); err != nil {
			t.Fatalf("provider add: %v\n%s", err, out)
		}
		eventually(t, within, name+" starting", func() bool {
			r := providerStates(t, endpoint)[name].Readiness
			return r == wire.DeclarationReadinessStarting || r == wire.DeclarationReadinessRestarting
		})
		return folder
	}
	type found struct {
		page content.InventoryPage
		err  error
	}
	read := func(ctx context.Context, call func(context.Context) (content.InventoryPage, error)) <-chan found {
		answer := make(chan found, 1)
		go func() {
			page, err := call(ctx)
			answer <- found{page, err}
		}()
		return answer
	}
	find := func(ctx context.Context) (content.InventoryPage, error) { return inventory.WithContext(ctx).Find(digest) }
	listStore := func(ctx context.Context) (content.InventoryPage, error) {
		return inventory.WithContext(ctx).ListStore(heldFixtureStore, "", 64)
	}
	// waiting fails the test when a read answered before its source changed.
	waiting := func(what string, answers ...<-chan found) {
		t.Helper()
		providerStates(t, endpoint)
		for _, answer := range answers {
			select {
			case got := <-answer:
				t.Fatalf("%s answered while its source was starting: %+v %v", what, got.page, got.err)
			default:
			}
		}
	}
	remove := func(name string) {
		t.Helper()
		if out, err := runProvider(t, append([]string{"remove", name}, endpoint...)...); err != nil {
			t.Fatalf("remove %s: %v\n%s", name, err, out)
		}
	}
	suffix := time.Now().UnixNano() % 1_000_000_000

	// A source that becomes ready late: Find and ListStore wait, then read it.
	late := fmt.Sprintf("late-source-%d", suffix)
	folder := declare(late)
	found1, listed := read(t.Context(), find), read(t.Context(), listStore)
	waiting("a read of a late source", found1, listed)
	if err := os.WriteFile(filepath.Join(folder, "ready"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := <-found1; got.err != nil || got.page.Outcome != content.InventoryOutcomePage || len(got.page.Manifests) != 1 {
		t.Fatalf("Find during the start: %+v %v", got.page, got.err)
	}
	if got := <-listed; got.err != nil || got.page.Outcome != content.InventoryOutcomePage || len(got.page.Manifests) != 1 ||
		len(got.page.Stores) != 1 || got.page.Stores[0].Name != heldFixtureStore {
		t.Fatalf("ListStore during the start: %+v %v", got.page, got.err)
	}
	remove(late)

	// The caller's deadline ends first: unavailable, or the caller's own
	// deadline error when its end reaches the caller before the answer.
	edited := fmt.Sprintf("edited-source-%d", suffix)
	declare(edited)
	short, cancel := context.WithTimeout(t.Context(), within/128)
	defer cancel()
	if got := <-read(short, find); !errors.Is(got.err, context.DeadlineExceeded) && (got.err != nil || got.page.Outcome != content.InventoryOutcomeUnavailable) {
		t.Fatalf("Find past its deadline: %+v %v", got.page, got.err)
	}

	// The declaration is replaced while a Find waits: the new one is read.
	found2 := read(t.Context(), find)
	waiting("a read of a source about to be replaced", found2)
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistryV2(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := registry.WithContext(t.Context()).DeclarationsPinned()
	if err != nil || pinned.Outcome != wire.DeclarationListOutcomePage {
		t.Fatalf("declarations: %+v %v", pinned.Outcome, err)
	}
	var declaration wire.PinnedDeclaration
	for _, state := range pinned.Declarations {
		if state.State.Declaration.Name == edited {
			declaration = wire.PinnedDeclaration{Declaration: state.State.Declaration, SupportedExtensions: state.SupportedExtensions,
				RemoteServerKeySHA256: state.RemoteServerKeySHA256}
		}
	}
	// The edit points the source at a folder whose ready file is written.
	ready := t.TempDir()
	for _, name := range []string{"model.gguf", "pin", "ready"} {
		data, _ := os.ReadFile(filepath.Join(declaration.Declaration.Arguments[len(declaration.Declaration.Arguments)-1], name))
		if err := os.WriteFile(filepath.Join(ready, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	declaration.Declaration.Arguments[len(declaration.Declaration.Arguments)-1] = ready
	if change, err := registry.WithContext(t.Context()).ReplacePinned(pinned.Revision, declaration); err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("replace %s: %+v %v", edited, change, err)
	}
	if got := <-found2; got.err != nil || got.page.Outcome != content.InventoryOutcomePage || len(got.page.Manifests) != 1 {
		t.Fatalf("Find across the replaced declaration: %+v %v", got.page, got.err)
	}
	remove(edited)

	// A source removed while a Find waits holds nothing.
	never := fmt.Sprintf("never-source-%d", suffix)
	declare(never)
	found3 := read(t.Context(), find)
	waiting("a read of a source about to be removed", found3)
	remove(never)
	if got := <-found3; got.err != nil || got.page.Outcome != content.InventoryOutcomePage || len(got.page.Manifests) != 0 {
		t.Fatalf("Find after the starting source was removed: %+v %v", got.page, got.err)
	}
}
