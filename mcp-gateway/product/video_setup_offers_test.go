package product

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The video step names the first video offer of the installed video
// package, its size, its peak and its measured times from the offer alone:
// a package root whose LTX-2.5 offer states other numbers moves every one.
func TestVideoSetupFromOffers(t *testing.T) {
	var facts gateway.EngineFacts = GatewayEngines{}
	if _, _, ok := facts.VideoSetupModel(); !ok {
		t.Skip("no reviewed video engine on this platform")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "adopters", "sdcpp", "manifest", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var first map[string]any
	for _, o := range document["offers"].([]any) {
		offer := o.(map[string]any)
		if slices.Contains(offer["modalities"].([]any), any("video")) {
			first = offer
			break
		}
	}
	if first == nil || first["model"] != "ltx-2.5" {
		t.Fatalf("the sd.cpp package's first video offer is %v, not ltx-2.5", first["model"])
	}
	resources := first["resources"].(map[string]any)
	resources["peak"] = resources["peak"].(float64) + 1
	first["timings"] = []any{map[string]any{"size": "512x512", "frames": 25, "seconds": 161}, map[string]any{"size": "1280x704", "frames": 121, "seconds": 904}}
	changed, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join("..", "..", "adopters", "sdcpp", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	var named struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(manifest, &named); err != nil {
		t.Fatal(err)
	}
	engines := filepath.Join(t.TempDir(), "engines")
	root := filepath.Join(engines, "sdcpp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "models.json"), changed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oa-engine.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	priorFiles, priorRoots := installedOffersFiles, installedRoots
	t.Cleanup(func() { installedOffersFiles, installedRoots = priorFiles, priorRoots })
	installedOffersFiles = func(context.Context) ([]EngineOffersFile, error) { return nil, nil }
	installedRoots = func() []InstalledPackage { return PackageRootsIn(engines) }

	name, title, _ := facts.VideoSetupModel()
	download, need, presets := facts.VideoSetupNeeds()
	want := []gateway.PresetTime{{Size: "512x512", Frames: 25, Seconds: 161}, {Size: "1280x704", Frames: 121, Seconds: 904}}
	if name != "ltx-2.5" || title != "LTX-2.5" || download != 52_681_440_148 || need != 53<<30+1 || !slices.Equal(presets, want) {
		t.Fatalf("video offer %q %q download %d need %d presets %+v", name, title, download, need, presets)
	}
}
