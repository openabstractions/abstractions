package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

func TestBorrowInstallationKeepsBlockAndRemovalForTheExactModel(t *testing.T) {
	r := testRights(t, t.TempDir())
	var options host.Options
	if err := r.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := r.installContext(t.Context(), options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "modelhostd.exe")
	subject := rwire.Subject{Account: r.owner, Program: program}
	resource := residency.ResourceModel("sha256:" + strings.Repeat("a", 64))
	other := residency.ResourceModel("sha256:" + strings.Repeat("b", 64))
	install := func(resource string) {
		t.Helper()
		if err := r.installFor(t.Context(), []string{program}, []installationRule{{storage.BorrowAction, resource}}); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(resource string, want rwire.DecisionOutcome) {
		t.Helper()
		if got := r.policy.DecideContext(t.Context(), subject, storage.BorrowAction, resource); got.Outcome != want {
			t.Fatalf("decide %s = %+v, want %v", resource, got, want)
		}
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomePermitted)
	decide(other, rwire.DecisionOutcomeNotGranted)
	if err := r.policy.Set(subject, storage.BorrowAction, resource, false); err != nil {
		t.Fatal(err)
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomeDenied)
	if err := r.policy.Revoke(subject, storage.BorrowAction, resource); err != nil {
		t.Fatal(err)
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomeNotGranted)
}

// Architect ruling 2026-12-06: a model is enrolled for Borrow by its store's
// provenance and its lent digests. The store is read, local, without a domain
// and accepted for a shipped inventory source; every lent entry has a hashed
// or named digest, name-addressed included; no second store publishes the id
// with other digests.
func TestBorrowEnrollmentAcceptsCurrentTrustedLocalManifestOnly(t *testing.T) {
	shipped := filepath.Join(t.TempDir(), "inventoryd.exe")
	foreign := filepath.Join(t.TempDir(), "inventoryd.exe")
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	weights := content.Entry{Role: "weights", Digest: digest("c"), Evidence: content.EvidenceHashed, Locator: "model.gguf"}
	license := content.Entry{Role: "license", Evidence: content.EvidenceNone, Locator: "LICENSE"}
	m := content.Manifest{ID: digest("a"), Store: "store", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{weights, license}}
	for _, name := range []string{"present", "missing", "superseded", "stale store", "foreign source", "store with domain", "remote store",
		"name addressed hashed", "name addressed undigested", "name addressed foreign evidence", "second store same digest", "second store other digest", "unread second store",
		"store name shared with a foreign source", "store name reported twice"} {
		t.Run(name, func(t *testing.T) {
			manifest := m
			manifest.Entries = slices.Clone(m.Entries)
			current := storageservice.ComposedInventory{Stores: []content.Store{{Name: m.Store, Placement: content.PlacementLocal}},
				Manifests: []content.ManifestHolders{{Manifest: manifest}}}
			designated := []storageservice.DesignatedSource{{Program: shipped, Stores: []string{m.Store}}}
			second := func(d string, errors []content.StoreError) {
				other := manifest
				other.Store, other.Entries = "other", []content.Entry{{Role: "weights", Digest: d, Evidence: content.EvidenceHashed, Locator: "x.gguf"}}
				current.Stores = append(current.Stores, content.Store{Name: "other", Placement: content.PlacementLocal, Errors: errors})
				current.Manifests = append(current.Manifests, content.ManifestHolders{Manifest: other})
			}
			want := true
			switch name {
			case "missing":
				current.Manifests, want = nil, false
			case "superseded":
				current.Manifests[0].Manifest.SupersededBy, want = digest("b"), false
			case "stale store":
				current.Stores[0].Errors, want = []content.StoreError{{Detail: storage.StaleObservationError}}, false
			case "foreign source":
				designated[0].Program, want = foreign, false
			case "store with domain":
				current.Stores[0].Domain, want = "remote", false
			case "remote store":
				current.Stores[0].Placement, want = content.PlacementRemote, false
			case "name addressed hashed":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
			case "name addressed undigested":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
				current.Manifests[0].Manifest.Entries = append(current.Manifests[0].Manifest.Entries,
					content.Entry{Role: "projector", Evidence: content.EvidenceNone, Locator: "mmproj.gguf"})
				want = false
			case "name addressed foreign evidence":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
				current.Manifests[0].Manifest.Entries[0].Evidence, want = content.EvidenceForeign, false
			case "second store same digest":
				second(weights.Digest, nil)
			case "second store other digest":
				second(digest("d"), nil)
				want = false
			case "store name shared with a foreign source":
				designated, want = append(designated, storageservice.DesignatedSource{Program: foreign, Stores: []string{m.Store}}), false
			case "store name reported twice":
				current.Stores, want = append(current.Stores, current.Stores[0]), false
			case "unread second store":
				second(digest("d"), []content.StoreError{{Detail: storage.StaleObservationError}})
			}
			got := borrowModelResources(current, shippedStores(designated, []string{shipped}))
			if got[residency.ResourceModel(m.ID)] != want {
				t.Fatalf("exact borrow resources = %v, want enrolled %v", got, want)
			}
		})
	}
}

// installedModelHostPackage places an engine package that declares the model
// host in the administrator-only engines folder of the per-machine
// installation machine, as 0.9.1 ships it. It returns the package's program
// and the installation's declarations folder.
func installedModelHostPackage(t *testing.T, machine string) (program, declarations string) {
	t.Helper()
	root := filepath.Join(machine, enginePackagesDir, "acme")
	declarations = filepath.Join(machine, oasetup.InstallationDeclarationsDir)
	for _, folder := range []string{root, declarations} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program = copyTestBinaryTo(t, root, "acme-provider")
	declared, err := json.Marshal(registry3LegacyFile(modelHostName, filepath.Base(program)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), declared, 0o600); err != nil {
		t.Fatal(err)
	}
	savedImage, savedCheck := standingPackageImage, integrationMachineCheck
	t.Cleanup(func() { standingPackageImage, integrationMachineCheck = savedImage, savedCheck })
	standingPackageImage = func(candidate string, protected bool) bool {
		return protected && identity.SamePathName(candidate, program)
	}
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, program) {
			return nil
		}
		return savedCheck(image)
	}
	return program, declarations
}

// borrowVerifyReader is an inventory source whose Verify starts the hash of
// a model; hashed runs once the source has recorded its digest.
type borrowVerifyReader struct {
	verified chan string
	hashed   func()
}

func (borrowVerifyReader) Snapshot(string, int64) (content.SourcePage, error) {
	return content.SourcePage{Outcome: content.SourcePageOutcomeUnavailable}, nil
}

func (r borrowVerifyReader) Verify(target string) (content.SourcePage, error) {
	r.verified <- target
	if r.hashed != nil {
		go r.hashed()
	}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage}, nil
}

// A fresh GGUF in a shipped source's store has no digest, so the model host
// holds no borrow rule for it. A load about to borrow it asks the source to
// hash it, reads its file at once and logs one line; the digest the source
// records reaches the next inventory observation, which writes the rule,
// and the next load borrows.
func TestBorrowHashesAModelWithNoDigestThenWritesItsRule(t *testing.T) {
	r := testRights(t, t.TempDir())
	var options host.Options
	if err := r.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := r.installContext(t.Context(), options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}
	machine := installedPerMachine(t)
	borrower, declarations := installedModelHostPackage(t, machine)
	inventory := filepath.Join(machine, "inventoryd.exe")
	var lines []string
	providers := &runtimeProviders{installation: declarations, report: func(err error) { lines = append(lines, err.Error()) }, supervisors: map[string]*providerSupervisor{
		modelHostName: {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: modelHostName, Program: borrower}}},
		"local-stores": {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: "local-stores", Program: inventory, Contracts: []string{storageInventorySource}}}},
	}}
	b := &runtimeBorrow{rights: r, providers: providers}
	ctx := t.Context()
	generation := inventoryGeneration{registry: make(chan struct{})}
	fresh := content.Manifest{ID: "sha256:" + strings.Repeat("a", 64), Store: "lmstudio", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{{Role: "weights", Evidence: content.EvidenceNone, Locator: "oa-check/model.gguf"}}}
	hashed := fresh
	hashed.Entries = []content.Entry{{Role: "weights", Digest: "sha256:" + strings.Repeat("c", 64), Evidence: content.EvidenceHashed, Locator: "oa-check/model.gguf"}}
	stores := []content.Store{{Name: "lmstudio", Placement: content.PlacementLocal}}
	reader := borrowVerifyReader{verified: make(chan string, 2)}
	designated := []storageservice.DesignatedSource{{Program: inventory, Stores: []string{"lmstudio"}}}
	reader.hashed = func() {
		if err := b.observe(ctx, storageservice.ComposedInventory{Stores: stores, Manifests: []content.ManifestHolders{{Manifest: hashed}}}, designated, generation); err != nil {
			t.Error(err)
		}
	}
	designated[0].Reader = reader
	b.sources = func(context.Context) []storageservice.DesignatedSource { return designated }
	if err := b.observe(ctx, storageservice.ComposedInventory{Stores: stores, Manifests: []content.ManifestHolders{{Manifest: fresh}}}, designated, generation); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: borrower}
	resource := residency.ResourceModel(fresh.ID)
	if got := r.policy.DecideContext(ctx, subject, storage.BorrowAction, resource); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("a model with no digest was borrowable before it was hashed")
	}

	// The load does not wait for the hash: it reads the file and logs one
	// line, and the source starts hashing the model.
	recorded := make(chan struct{})
	hashing := reader.hashed
	reader.hashed = func() { hashing(); close(recorded) }
	designated[0].Reader = reader
	if err := b.observe(ctx, storageservice.ComposedInventory{Stores: stores, Manifests: []content.ManifestHolders{{Manifest: fresh}}}, designated, generation); err != nil {
		t.Fatal(err)
	}
	lines = nil
	if b.awaitDigest(ctx, resource) {
		t.Fatal("a load borrowed an unhashed model")
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "no recorded digest") {
		t.Fatalf("lines %q, want one line naming the hash", lines)
	}
	if got := <-reader.verified; got != fresh.ID {
		t.Fatalf("verified %q, want %q", got, fresh.ID)
	}
	<-recorded
	// The next load borrows.
	if !b.awaitDigest(ctx, resource) {
		t.Fatalf("the load after the hash did not borrow: %q", lines)
	}
	if got := r.policy.DecideContext(ctx, subject, storage.BorrowAction, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("borrow after the hash = %+v", got)
	}
}

// borrowHeldReader is an inventory source whose Verify holds until release
// closes, and counts its calls.
type borrowHeldReader struct {
	calls   chan string
	release chan struct{}
}

func (borrowHeldReader) Snapshot(string, int64) (content.SourcePage, error) {
	return content.SourcePage{Outcome: content.SourcePageOutcomeUnavailable}, nil
}

func (r borrowHeldReader) Verify(target string) (content.SourcePage, error) {
	r.calls <- target
	<-r.release
	return content.SourcePage{Outcome: content.SourcePageOutcomePage}, nil
}

// borrowWithHeldVerify is a model host borrower with one unhashed model in
// a shipped source's store whose Verify holds; it returns the model's
// resource and the reported lines.
func borrowWithHeldVerify(t *testing.T, reader borrowHeldReader) (*runtimeBorrow, string, *[]string) {
	t.Helper()
	r := testRights(t, t.TempDir())
	var options host.Options
	if err := r.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := r.installContext(t.Context(), options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}
	machine := installedPerMachine(t)
	borrower, declarations := installedModelHostPackage(t, machine)
	inventory := filepath.Join(machine, "inventoryd.exe")
	var mu sync.Mutex
	lines := &[]string{}
	providers := &runtimeProviders{installation: declarations, report: func(err error) { mu.Lock(); *lines = append(*lines, err.Error()); mu.Unlock() },
		supervisors: map[string]*providerSupervisor{
			modelHostName: {file: providerFile{Source: declarationSourceInstallation,
				Declaration: providerDeclaration{Name: modelHostName, Program: borrower}}},
			"local-stores": {file: providerFile{Source: declarationSourceInstallation,
				Declaration: providerDeclaration{Name: "local-stores", Program: inventory, Contracts: []string{storageInventorySource}}}},
		}}
	b := &runtimeBorrow{rights: r, providers: providers, life: t.Context()}
	fresh := content.Manifest{ID: "sha256:" + strings.Repeat("a", 64), Store: "lmstudio", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{{Role: "weights", Evidence: content.EvidenceNone, Locator: "oa-check/model.gguf"}}}
	designated := []storageservice.DesignatedSource{{Program: inventory, Stores: []string{"lmstudio"}, Reader: reader}}
	b.sources = func(context.Context) []storageservice.DesignatedSource { return designated }
	stores := []content.Store{{Name: "lmstudio", Placement: content.PlacementLocal}}
	if err := b.observe(t.Context(), storageservice.ComposedInventory{Stores: stores, Manifests: []content.ManifestHolders{{Manifest: fresh}}},
		designated, inventoryGeneration{registry: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	*lines = nil
	return b, residency.ResourceModel(fresh.ID), lines
}

// A load about to borrow an unhashed model answers at once while its
// inventory source is still reading the stores for the hash.
func TestALoadNeverWaitsForTheHashCheck(t *testing.T) {
	reader := borrowHeldReader{calls: make(chan string, 4), release: make(chan struct{})}
	defer close(reader.release)
	b, resource, _ := borrowWithHeldVerify(t, reader)
	if b.awaitDigest(t.Context(), resource) {
		t.Fatal("a load borrowed an unhashed model")
	}
	<-reader.calls
}

// Every load of an unhashed model asks for its hash again, and the model's
// line is written once.
func TestAnUnhashedModelIsReportedOnce(t *testing.T) {
	reader := borrowHeldReader{calls: make(chan string, 64), release: make(chan struct{})}
	close(reader.release)
	b, resource, lines := borrowWithHeldVerify(t, reader)
	for calls := 0; calls < 2; {
		if b.awaitDigest(t.Context(), resource) {
			t.Fatal("a load borrowed an unhashed model")
		}
		select {
		case <-reader.calls:
			calls++
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		default:
		}
	}
	b.verifyMu.Lock()
	defer b.verifyMu.Unlock()
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "no recorded digest") {
		t.Fatalf("lines %q, want one line for the model", *lines)
	}
}
