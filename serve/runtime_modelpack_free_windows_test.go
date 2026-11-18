package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

func TestRuntimeShippedPackPolicyKeepsLooseModelAfterRestart(t *testing.T) {
	b := newPackBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("klein.safetensors", body, packTestOperator)
	r := b.packed(digest)
	if r.result.Outcome != modelpack.IngestPacked {
		t.Fatalf("pack %+v; log:\n%s", r.result, b.logs)
	}
	plain := r.file.Path
	before, err := os.Stat(plain)
	if err != nil {
		t.Fatal(err)
	}
	// A model packed before: the runtime that settles it runs the shipped
	// policy.
	b.stop()
	shipped := newRuntimePacking(b.logs.logf)
	if _, _, err := shipped.open(packingSetup{ctx: t.Context(), state: b.state}); err != nil {
		t.Fatal(err)
	}
	loader, err := modelpack.OpenLoader(modelplace.ModelStoreIn(b.state), modelpack.LoaderOptions{Context: t.Context(), Name: "provider", Conditions: mainsCores{}, Logf: b.logs.logf})
	if err != nil {
		t.Fatal(err)
	}
	fillAndProve(t, loader, digest, int64(len(body)))
	store := shipped.store.Load()
	if store == nil {
		t.Fatal("the packer did not open its store")
	}
	if removed, err := store.catalogue.Settle(); err != nil || len(removed) != 0 {
		t.Fatalf("settlement under the shipped policy removed %v: %v", removed, err)
	}
	kept, err := os.ReadFile(plain)
	if err != nil || !bytes.Equal(kept, body) {
		t.Fatalf("loose model after settlement differs from the download: %v", err)
	}

	restarted := newRuntimePacking(b.logs.logf)
	ctx, cancel := context.WithCancel(t.Context())
	wait := restarted.serve(ctx, packingSetup{state: b.state})
	cancel()
	wait()
	after, err := os.Stat(plain)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("loose model lost its identity during restart: %v", err)
	}
	kept, err = os.ReadFile(plain)
	if err != nil || !bytes.Equal(kept, body) {
		t.Fatalf("loose model after restart differs from the download: %v", err)
	}
	if held := restarted.packagesHeld(); len(held) != 1 || held[0].Digest != digest {
		t.Fatalf("the proved package did not survive restart: %+v", held)
	}
	removed, err := restarted.store.Load().catalogue.Remove(t.Context(), digest, nil, nil)
	if err != nil || len(removed.Removed) != 2 {
		t.Fatalf("explicit catalogue removal: %+v, %v", removed, err)
	}
	if _, err := os.Stat(plain); !os.IsNotExist(err) {
		t.Fatalf("loose model after explicit removal: %v", err)
	}
}

// Provider kit INF-MP16 ("Names of one file", "Listing"), rulings
// 2026-11-22 §2 "Which copy is kept", with replace_plain on: Setup's
// download of a BF16 model lands in the runtime's job store, is packed, and
// is hard-linked into OA's picture store (JOB-A17). The runtime records
// both names. Once a provider proves a fill of the package, the runtime's
// settle pass removes both names and the disk holds the package alone. The
// router keeps the model listed from OA's model store, and a provider loads
// it from the package, proving every byte against the model's digest.
func TestRuntimeFreesAPackedBF16ModelAndKeepsItListed(t *testing.T) {
	picture := t.TempDir()
	composed := storageservice.ComposedInventory{Stores: []content.Store{{Name: setupPictureStore, Locator: picture,
		Placement: content.PlacementLocal, Present: true}}}
	policy := modelpack.DefaultPackPolicy()
	policy.ReplacePlain = true
	b := newPackBed(t, func(s *packingSetup) {
		s.policy = &policy
		s.readers = pathReaders{view: func() (pathReaderView, error) { return pathReaderViewOf(composed), nil }}
	})
	b.provider.SetLinkAuthority(func(*identity.Peer, string) error { return nil })
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("klein.safetensors", body, packTestOperator)
	id := b.identityOf("klein.safetensors", packTestOperator)
	ops := b.provider.BindOperationsBinding(b.bindingOf(packTestOperator))

	// Setup links the result into its picture store as soon as the job
	// completes, before or after the pack records it.
	placed := filepath.Join(picture, "flux2-klein-4b", "transformer.safetensors")
	if err := os.MkdirAll(filepath.Dir(placed), 0o700); err != nil {
		t.Fatal(err)
	}
	if r, err := ops.LinkResult(id, placed); err != nil || r.Outcome != api.LinkOutcomeLinked {
		t.Fatalf("link %+v: %v", r, err)
	}
	r := b.packed(digest)
	if r.result.Outcome != modelpack.IngestPacked {
		t.Fatalf("pack %+v; log:\n%s", r.result, b.logs)
	}
	catalogue, _ := b.catalogue()
	names := func() []string {
		e, _ := catalogue.Lookup(digest)
		var out []string
		for _, rep := range e.Representations {
			if rep.Kind == modelpack.KindPlain {
				out = append(out, rep.Path)
			}
		}
		slices.Sort(out)
		return out
	}
	want := []string{r.file.Path, placed}
	slices.Sort(want)
	for deadline := testWaitDeadline(t); !slices.Equal(names(), want); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("plain names %v, want %v; log:\n%s", names(), want, b.logs)
		}
	}

	// No loader filled the package yet: the router holds the model once,
	// from its plain file.
	if held := b.packing.packagesHeld(); len(held) != 1 || held[0].Digest != digest {
		t.Fatalf("held before a proven fill: %+v", held)
	}

	// A provider host fills the package and proves it (INF-MP17).
	loader, err := modelpack.OpenLoader(modelplace.ModelStoreIn(b.state), modelpack.LoaderOptions{Context: t.Context(), Name: "provider", Conditions: mainsCores{}, Logf: b.logs.logf})
	if err != nil {
		t.Fatal(err)
	}
	fillAndProve(t, loader, digest, int64(len(body)))

	// The runtime's settle pass removes both names.
	store := b.packing.store.Load()
	if store == nil {
		t.Fatal("the packer did not open its store")
	}
	removed, err := store.catalogue.Settle()
	if err != nil {
		t.Fatal(err)
	}
	// The runtime settles by itself once the fill is proven, so this pass may
	// find some of the names already gone. It removes no other name.
	for _, p := range removed {
		if !slices.Contains(want, p) {
			t.Fatalf("removed %v, want only %v; log:\n%s", removed, want, b.logs)
		}
	}
	for _, p := range want {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s stands: %v", p, err)
		}
	}
	if read, err := ops.ReadResult(id, 0, 64); err == nil && read.Outcome == api.ResultOutcomeData {
		t.Fatalf("the job's result still reads: %+v", read.Outcome)
	}

	// The router lists the model from OA's model store alone: the picture
	// store no longer holds the file.
	host, err := router.NewNative("pytorch-image", "fixture", listen.ServerExpectation{}, []string{"image:fixture-bf16"}, []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	projectProviderEngineGuide(host, &registration.ProviderFacet{
		Recipes: []registration.ModelRecipe{{Model: "fixture-bf16", Engine: pyTorchEngineID, Modalities: []string{router.ProfileImage},
			Objects: []registration.RecipeObject{{Role: "model", Digest: digest}}}},
		Engines: []registration.EngineFact{{ID: pyTorchEngineID, Name: "PyTorch"}}}, engineSource(host.BindingID))
	routes := router.New(host)
	routes.SetHeld(heldObjects(composed))
	if got := offeredNames(t, routes, router.ProfileImage); len(got) != 0 {
		t.Fatalf("offered %v with no copy held", got)
	}
	provenance := &inventoryProvenance{packing: b.packing}
	routes.SetHeld(append(heldObjects(composed), provenance.alsoHeld(context.Background(), nil)...))
	if got := offeredNames(t, routes, router.ProfileImage); !slices.Equal(got, []string{"fixture-bf16"}) {
		t.Fatalf("offered %v, want the packaged model; log:\n%s", got, b.logs)
	}
	families, _ := routes.Models(true)
	i := slices.IndexFunc(families, func(f router.Family) bool {
		return slices.ContainsFunc(f.Names, func(a router.Alias) bool { return a.Name == "fixture-bf16" && a.Servable })
	})
	if i < 0 {
		t.Fatalf("families %+v list no servable fixture-bf16", families)
	}

	// The next load fills from the package with no plain file anywhere, and
	// its proof hashes every byte against the model's digest.
	fillAndProve(t, loader, digest, int64(len(body)))
}

// fillAndProve fills object from its admitted package as a provider host
// does and proves the section, which reports the proven fill.
func fillAndProve(t *testing.T, loader *modelpack.Loader, object string, length int64) {
	t.Helper()
	rep, ok := loader.Package(object)
	if !ok {
		t.Fatal("no package to load from")
	}
	s, _, err := loader.Fill(context.Background(), rep, object, length, nil)
	if err != nil {
		t.Fatal(err)
	}
	proven := make(chan error, 1)
	loader.Prove(s, rep, func(err error) { proven <- err })
	s.Close()
	loader.Wait()
	select {
	case err := <-proven:
		t.Fatalf("the proof found the package damaged: %v", err)
	default:
	}
	e, ok := loader.Catalogue().Lookup(object)
	if !ok || !slices.ContainsFunc(e.Representations, func(r modelpack.Representation) bool {
		return r.Kind == modelpack.KindArchive && r.FillProven && !r.Damaged
	}) {
		t.Fatalf("entry %+v: no proven fill", e)
	}
}
