package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestAutomaticPermissionReceiptKeptAcrossProgramSpelling(t *testing.T) {
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{ActionInventoryProvide}, nil); err != nil {
		t.Fatal(err)
	}
	target := appliedRule{filepath.Join(t.TempDir(), "inventory.exe"), ActionInventoryProvide, ResourceStore("removed")}
	alias := target
	alias.Program = strings.ToUpper(alias.Program)
	for _, key := range []appliedRule{target, alias} {
		if err := r.writeMarkerContext(t.Context(), defaultsMarker{Applied: []appliedRule{key}}); err != nil {
			t.Fatal(err)
		}
	}
	marker := readMarker(t, r)
	if !slices.Contains(marker.Applied, target) || slices.Contains(marker.Applied, alias) {
		t.Fatal("another spelling repeated or replaced the stored receipt")
	}
}

func TestAutomaticPermissionAdoptionReadsPublished081Registrations(t *testing.T) {
	state := t.TempDir()
	copyUpgradeState(t, upgrade081State, state)
	r := testRights(t, state)
	t.Cleanup(r.close)
	if err := r.install([]string{ActionInventoryProvide, resourceservice.ActionHold}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	store := &applicationV3Registrations{dir: nativeRegistrationPath(state)}
	prior, complete := store.priorAutomaticPermissionTargets(ctx, state, nil)
	if !complete || len(prior) != 22 {
		t.Fatalf("saved 0.8.1 registrations: %d targets, complete %t", len(prior), complete)
	}
	// The archive names Sandbox installation paths. Match their recorded
	// strings only, without trying to open them on the test host.
	r.beginAutomaticPermissionAdoption(ctx)
	marker := readMarker(t, r)
	if r.automaticReceipts.adoptionPending.Load() || !slices.Contains(marker.Applied, automaticPermissionAdoption) {
		t.Fatal("the complete saved registry did not finish adoption")
	}
	for _, target := range prior {
		if !slices.Contains(marker.Applied, target) {
			t.Fatalf("saved target received no receipt: %s on %s", target.Action, target.Resource)
		}
	}
	for _, rule := range installedRules(t, r) {
		if slices.Contains(prior, automaticPermissionTarget(rule)) {
			t.Fatalf("adoption wrote a rule for the archived %s on %s", rule.Action, rule.Resource)
		}
	}
	newStore := r.permissionRules(filepath.Join(t.TempDir(), "new-store.exe"), []installationRule{{ActionInventoryProvide, ResourceStore("new-store")}})[0]
	edit := rights.RuleEdit{By: r.self(), Why: providerAddWhy}
	if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{newStore}, edit); err != nil {
		t.Fatal(err)
	}
	if seen := r.policy.ReadRule(newStore.Subject, newStore.Action, newStore.Resource); seen.Outcome != rwire.RuleReadOutcomeFound || seen.Record == nil || !seen.Record.Rule.Permit {
		t.Fatalf("adoption did not admit a new provider's store: %+v", seen)
	}
}

func TestAutomaticPermissionAdoptionLeavesUnprovedPublishedStatePending(t *testing.T) {
	for _, name := range []string{"interrupted predecessor", "mixed successor payload", "missing marker"} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			copyUpgradeState(t, upgrade081State, state)
			dir := nativeRegistrationPath(state)
			path := filepath.Join(dir, "index.json")
			data, err := os.ReadFile(path)
			var index registrationProgramIndex
			if err != nil || registrationStrict(data, &index) != nil || len(index.Programs) != 2 {
				t.Fatalf("fixture registry: %v", err)
			}
			switch name {
			case "interrupted predecessor":
				index.Programs = index.Programs[:1]
			case "mixed successor payload":
				store := &applicationV3Registrations{dir: dir}
				ref := &index.Programs[0]
				legacy, err := store.readProgramFile(t.Context(), *ref)
				successor, projected := retainedCodeMembers(legacy)
				if err != nil || !projected || !publishedProviderPayload(legacy) || publishedProviderPayload(successor) {
					t.Fatalf("fixture did not supply old/new code layout: %v", err)
				}
				ref.Hash, ref.Bytes = applicationV3Hash(successor), int64(len(successor))
				if err := os.WriteFile(store.filePath(ref.Revision), successor, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			data, err = registrationJSON(index)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			r := testRights(t, state)
			t.Cleanup(r.close)
			if name != "missing marker" {
				if err := r.install([]string{ActionInventoryProvide}, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.beginAutomaticPermissionAdoption(t.Context())
			if !r.automaticReceipts.adoptionPending.Load() {
				t.Fatal("incomplete prior state was treated as adopted")
			}
			marker, err := r.readMarker()
			if err != nil || slices.Contains(marker.Applied, automaticPermissionAdoption) {
				t.Fatalf("incomplete adoption changed the marker: %v", err)
			}
		})
	}
}

func TestAutomaticPermissionAdoptionUsesPredecessorOptionalFeatures(t *testing.T) {
	state := t.TempDir()
	copyUpgradeState(t, upgrade081State, state)
	store := &applicationV3Registrations{dir: nativeRegistrationPath(state)}
	path := filepath.Join(store.dir, "index.json")
	data, err := os.ReadFile(path)
	var index registrationProgramIndex
	if err != nil || registrationStrict(data, &index) != nil || len(index.Programs) != 2 {
		t.Fatalf("fixture registry: %v", err)
	}
	ctx := t.Context()
	_, err = store.readProgramIndex(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	var inventory string
	for _, record := range store.programs {
		if filepath.Base(record.Spec.Program) == "inventoryd.exe" {
			inventory = record.Key
		}
	}
	if inventory == "" {
		t.Fatal("the archive has no inventoryd record")
	}
	roster := &predecessorProviderRoster{tools: filepath.Dir(inventory), installed: map[string]bool{"local-stores": true, "lemonade-image": false}}
	if _, complete := store.priorAutomaticPermissionTargets(ctx, state, roster); complete {
		t.Fatal("an absent feature with a saved active registration was accepted")
	}
	index.Programs = []registrationProgramFile{store.programFiles[inventory]}
	data, err = registrationJSON(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, complete := store.priorAutomaticPermissionTargets(ctx, state, nil); complete {
		t.Fatal("an omitted feature was assumed from missing Registry rows")
	}
	if targets, complete := store.priorAutomaticPermissionTargets(ctx, state, roster); !complete || len(targets) != 19 {
		t.Fatalf("one verified optional feature: %d targets, complete %t", len(targets), complete)
	}
	roster.tools = t.TempDir()
	if _, complete := store.priorAutomaticPermissionTargets(ctx, state, roster); complete {
		t.Fatal("the archived provider was admitted for a different predecessor install root")
	}
}

func TestAutomaticPermissionAdoptionCanProveAnEmptyPredecessor(t *testing.T) {
	state := t.TempDir()
	store := &applicationV3Registrations{dir: nativeRegistrationPath(state)}
	roster := &predecessorProviderRoster{tools: t.TempDir(), installed: map[string]bool{"local-stores": false, "lemonade-image": false}}
	if targets, complete := store.priorAutomaticPermissionTargets(t.Context(), state, roster); !complete || len(targets) != 0 {
		t.Fatalf("no optional features and no saved registrations: %d targets, complete %t", len(targets), complete)
	}
	roster.installed["local-stores"] = true
	if _, complete := store.priorAutomaticPermissionTargets(t.Context(), state, roster); complete {
		t.Fatal("an empty registry stood in for the installed store feature")
	}
}
