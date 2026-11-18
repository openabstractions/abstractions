package main

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	model "github.com/openabstractions/abstraction-model/go"
	modelclient "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	router "github.com/openabstractions/abstraction-router/go"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestRuntimeFitRecipesReadsReviewedRecipeAndStorage(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current Program proof limitation on the AF_UNIX fixture")
	}
	set := sdcppOffer(t, "ltx-2.5")
	peak := product.OfferNeed(set)
	var permit atomic.Bool
	var memberMissing atomic.Bool
	var snapshots atomic.Int64
	local := func() (content.SourcePage, error) {
		snapshots.Add(1)
		return content.SourcePage{
			Outcome: content.SourcePageOutcomePage, Complete: true,
			Manifests: []content.ManifestHolders{{Manifest: content.Manifest{Store: "local-models", Entries: []content.Entry{{
				Digest: set.Files[0].Artifact.Digest, Size: set.Files[0].Artifact.Size, Evidence: content.EvidenceHashed,
			}}}}},
		}, nil
	}
	archive := func() (content.SourcePage, error) {
		snapshots.Add(1)
		page := content.SourcePage{Outcome: content.SourcePageOutcomePage, Complete: true}
		for i, file := range set.Files[1:] {
			page.Objects = append(page.Objects, content.ObjectHolders{Store: "download-archive", Object: content.Object{
				Digest: file.Artifact.Digest, Size: file.Artifact.Size, Evidence: content.EvidenceNamed, Partial: i == 0 && memberMissing.Load(),
			}})
		}
		// A listing may contain other digests. Nothing about them reaches the caller.
		page.Objects = append(page.Objects, content.ObjectHolders{Store: "download-archive", Object: content.Object{
			Digest: "sha256:" + strings.Repeat("a", 64), Size: 1, Evidence: content.EvidenceHashed,
		}})
		return page, nil
	}
	sources := func(context.Context) []storageservice.DesignatedSource {
		return []storageservice.DesignatedSource{
			{Program: "fixture-store", Stores: []string{"local-models"}, Reader: recipeInventoryFixture(local)},
			{Program: "fixture-archive", Stores: []string{"download-archive"}, Reader: recipeInventoryFixture(archive)},
		}
	}
	fixed := instrument.NewFixed()
	fixed.Set(instrument.Card0, instrument.FixedResource{Capacity: peak + 1<<30})
	table := resourceservice.NewTable(fixed, nil, runtimeWait)
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	o, _ := isolatedRuntime(t)
	modelEndpoint := o.endpoint + "-model"
	h, err := host.Listen(host.Options{
		Endpoint: o.endpoint, ConfigEndpoint: o.configEndpoint, LogEndpoint: o.logEndpoint, ConfigWithoutMachine: true,
		ModelRegistry: model.NewServiceRegistry(), ModelEndpoint: modelEndpoint, ModelRecipes: recipeCatalogue(sources), ModelCatalogue: chatCatalogueRead(nil),
		Router: router.New(), RouterEndpoint: o.endpoint + "-router", ResourceTable: table,
		ResourceTableEndpoint: o.endpoint + "-table", ResourceLeases: book,
		RouterPolicy: func(_ context.Context, _ *identity.Peer, action, resource string) error {
			if permit.Load() && action == routerservice.ActionInventory && resource == routerservice.ResourceInventory {
				return nil
			}
			return errors.New("inventory read forbidden")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		h.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	c := modelclient.NewModelCatalogClient(listen.FrameClient{Endpoint: modelEndpoint, Server: fixtureServer(modelEndpoint)})
	fit := func(frames int64) modelclient.RecipeFitResult {
		t.Helper()
		got, err := c.WithContext(ctx).FitRecipes(modelclient.CatalogUseVideo, 1280, 704, frames)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := fit(121); got.Outcome != modelclient.FitOutcomeForbidden || snapshots.Load() != 0 {
		t.Fatalf("ungranted FitRecipes = %+v, Storage reads = %d", got, snapshots.Load())
	}
	permit.Store(true)
	got := fit(121)
	if got.Outcome != modelclient.FitOutcomeFitted || len(got.Recipes) != 1 || got.Pick == nil || *got.Pick != 0 || snapshots.Load() != 2 {
		t.Fatalf("authorized FitRecipes = %+v, Storage reads = %d", got, snapshots.Load())
	}
	row := got.Recipes[0]
	if row.Recipe != set.Model || row.Title != set.Title || row.NeedBytes != peak || !row.Complete || row.DownloadBytes != 0 ||
		row.EstimateSeconds == nil || *row.EstimateSeconds != 903 {
		t.Fatalf("recipe with complete Storage evidence: %+v", row)
	}
	memberMissing.Store(true)
	got = fit(97)
	if got.Outcome != modelclient.FitOutcomeFitted || len(got.Recipes) != 1 || snapshots.Load() != 4 {
		t.Fatalf("FitRecipes after incomplete transfer = %+v, Storage reads = %d", got, snapshots.Load())
	}
	row = got.Recipes[0]
	if row.Complete || row.DownloadBytes != product.OfferSize(set) || row.EstimateSeconds != nil {
		t.Fatalf("recipe without all evidence and with unmeasured shape: %+v", row)
	}
}

type recipeInventoryFixture func() (content.SourcePage, error)

func (f recipeInventoryFixture) Snapshot(string, int64) (content.SourcePage, error) { return f() }

func (recipeInventoryFixture) Verify(string) (content.SourcePage, error) {
	return content.SourcePage{}, errors.New("FitRecipes must not invoke a verifying read")
}
