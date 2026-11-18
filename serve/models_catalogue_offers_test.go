package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	modelidentity "github.com/openabstractions/abstraction-model/identity"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// withInstalledRoot makes the package root at root the only installed
// package whose models.json the runtime reads.
func withInstalledRoot(t *testing.T, root string) {
	t.Helper()
	saved := installedEngineOffers
	t.Cleanup(func() { installedEngineOffers = saved })
	installedEngineOffers = func(context.Context) ([]product.EngineOffersFile, error) {
		return []product.EngineOffersFile{{Engine: "llamacpp", Product: packageOffersProduct + "llamacpp", Path: filepath.Join(root, "models.json")}}, nil
	}
}

// recordedFit is the answer the compiled catalogue gave, recorded before it
// left the core.
type recordedFit struct {
	Outcome  string `json:"outcome"`
	Entries  []map[string]any
	Pick     *int64 `json:"pick"`
	Smallest *int64 `json:"smallest"`
}

// The llama.cpp package's own models.json, installed, gives Fit the answer
// the compiled catalogue gave: the same ranked models with the same sizes,
// needs and context on a small, a middle and a large computer, and the same
// context plans. The catalogue version names the package, and each source
// is the offer's own download address.
func TestFitFromOffersEqualsCompiledCatalogue(t *testing.T) {
	withInstalledRoot(t, privateInput(t, "..", "adopters", "llamacpp", "manifest"))
	raw, err := os.ReadFile(filepath.Join("testdata", "fit_compiled_catalogue_recorded.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	catalogue := chatCatalogue(t.Context(), nil)
	for _, gib := range []int64{16, 32, 48, 64} {
		pool := gib << 30
		for _, use := range []modelwire.CatalogUse{modelwire.CatalogUseChat, modelwire.CatalogUseCode} {
			key := use.String() + "@" + strconv.FormatInt(gib, 10)
			got := modelservice.FitCatalog(t.Context(), use, modelservice.CatalogSources{
				Catalogue: chatCatalogueRead(nil),
				Pool:      func(context.Context) (int64, error) { return pool, nil },
				Served:    func(context.Context, string) ([]modelservice.ServedFamily, error) { return nil, nil },
			})
			if got.CatalogVersion != "llama.cpp-vulkan@b13171-oa.3" {
				t.Fatalf("%s: catalogue version %q", key, got.CatalogVersion)
			}
			encoded, err := modelwire.ToJSON(got)
			if err != nil {
				t.Fatal(err)
			}
			var want, have recordedFit
			if err := json.Unmarshal(recorded[key], &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &have); err != nil {
				t.Fatal(err)
			}
			if len(have.Entries) != len(want.Entries) || have.Outcome != want.Outcome || !sameIndex(have.Pick, want.Pick) || !sameIndex(have.Smallest, want.Smallest) {
				t.Fatalf("%s: got %s\nwant %s", key, encoded, recorded[key])
			}
			for i := range want.Entries {
				w, h := want.Entries[i], have.Entries[i]
				file := w["source"].(map[string]any)["file"].(string)
				if locator, _ := h["source"].(map[string]any)["repo"].(string); !strings.HasSuffix(locator, "/"+file) {
					t.Fatalf("%s entry %d: source %v names no %s", key, i, h["source"], file)
				}
				delete(w, "source")
				delete(h, "source")
				a, _ := json.Marshal(w)
				b, _ := json.Marshal(h)
				if !bytes.Equal(a, b) {
					t.Fatalf("%s entry %d:\ngot  %s\nwant %s", key, i, b, a)
				}
			}
		}
		for _, family := range []string{"qwen4-35b-a3b", "qwen3.6-35b-a3b", "qwen4-35b-a3b-heretic"} {
			key := "plan:" + family + "@" + strconv.FormatInt(gib, 10)
			plan, ok := catalogue.PlanContext(family, pool, 0)
			encoded, _ := json.Marshal(map[string]any{"ok": ok, "plan": plan})
			var want, have any
			_ = json.Unmarshal(recorded[key], &want)
			_ = json.Unmarshal(encoded, &have)
			a, _ := json.Marshal(want)
			b, _ := json.Marshal(have)
			if !bytes.Equal(a, b) {
				t.Fatalf("%s:\ngot  %s\nwant %s", key, b, a)
			}
		}
	}
	for _, family := range []string{"qwen4-35b-a3b", "qwen3.6-35b-a3b", "qwen4-35b-a3b-heretic"} {
		var want string
		_ = json.Unmarshal(recorded["base:"+family], &want)
		if got := catalogue.FamilyBase(family); got != want {
			t.Fatalf("base of %s = %q, want %q", family, got, want)
		}
	}
}

func sameIndex(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// A stranger's package whose offer states no memory facts is listed: its
// need is its file plus the 1 GiB margin, with one log line for the offer.
func TestStrangerOfferFitsWithoutNumbers(t *testing.T) {
	root := t.TempDir()
	name, _, _, ok := modelhost.DefaultPackage("chat")
	if !ok {
		t.Fatal("the engine catalogue names no default chat package")
	}
	files := map[string]string{
		"oa-engine.json": `{"name":"` + name + `","version":"0.1.0"}`,
		"models.json": `{"offers":[{"model":"stranger-7b","title":"Stranger 7B","engine":"llamacpp","modalities":["chat"],"license":"MIT",
			"files":[{"role":"weights","name":"Stranger-7B-Q4.gguf","artifact":{"digest":"sha256:` + strings.Repeat("ab", 32) + `","size":4000000000},
			"sources":[{"scheme":"https","locator":"https://example.invalid/Stranger-7B-Q4.gguf"}]}]}]}`,
	}
	for file, body := range files {
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	withInstalledRoot(t, root)
	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })
	got := modelservice.FitCatalog(t.Context(), modelwire.CatalogUseChat, modelservice.CatalogSources{
		Catalogue: chatCatalogueRead(nil),
		Pool:      func(context.Context) (int64, error) { return 8 << 30, nil },
		Served:    func(context.Context, string) ([]modelservice.ServedFamily, error) { return nil, nil },
	})
	if got.Outcome != modelwire.FitOutcomeFitted || len(got.Entries) != 1 || got.CatalogVersion != name+"@0.1.0" {
		t.Fatalf("fit = %+v", got)
	}
	e := got.Entries[0]
	if e.Title != "Stranger 7B" || e.Family != modelidentity.Family("Stranger-7B-Q4.gguf") || e.NeedBytes != 4000000000+1<<30 || e.Fit != modelwire.FitFits || e.Context != 32768 {
		t.Fatalf("entry = %+v", e)
	}
	_ = chatCatalogue(t.Context(), nil)
	if n := strings.Count(logged.String(), "an offer states no cache size or startup residual; each absent number adds zero\" model=stranger-7b"); n != 1 {
		t.Fatalf("the offer's absent numbers logged %d lines: %s", n, logged.String())
	}
}

// A llama.cpp package installed by an earlier release, whose models.json
// states no memory facts, answers as the current package does: its offers
// take the engine catalogue's facts for the same model and files, and a
// person's chosen context keeps its sizes.
func TestEarlierPackageWithoutFactsAnswersAsBefore(t *testing.T) {
	pkg := privateInput(t, "..", "adopters", "llamacpp", "manifest")
	withInstalledRoot(t, pkg)
	current := chatCatalogue(t.Context(), nil)
	raw, err := os.ReadFile(filepath.Join(pkg, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for _, offer := range document["offers"].([]any) {
		for _, member := range []string{"resources", "max_context", "base_model"} {
			delete(offer.(map[string]any), member)
		}
	}
	earlier, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(pkg, "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "models.json"), earlier, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oa-engine.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	withInstalledRoot(t, root)
	old := chatCatalogue(t.Context(), nil)
	sources := modelservice.CatalogSources{
		Pool:   func(context.Context) (int64, error) { return 48 << 30, nil },
		Served: func(context.Context, string) ([]modelservice.ServedFamily, error) { return nil, nil },
	}
	a, _ := modelwire.ToJSON(old.Fit(t.Context(), modelwire.CatalogUseCode, sources))
	b, _ := modelwire.ToJSON(current.Fit(t.Context(), modelwire.CatalogUseCode, sources))
	if !bytes.Equal(a, b) {
		t.Fatalf("earlier package fit\n%s\nwant\n%s", a, b)
	}
	if plan, ok := old.PlanContext("qwen4-35b-a3b", 64<<30, 65536); !ok || plan.Context != 65536 || len(plan.Sizes) == 0 {
		t.Fatalf("the chosen context of an earlier package: %+v %v", plan, ok)
	}
}
