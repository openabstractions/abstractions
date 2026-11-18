package product

import (
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The video offer the gateway lists has the words, needs and presets of the
// package's offer and the sum of its files: LTX-2.5, about 53 GB, 53 GiB of
// memory and the two measured presets.
func TestVideoSetupOfferKeepsItsTitleAndSizes(t *testing.T) {
	withoutInstalledPackages(t)
	var facts gateway.EngineFacts = GatewayEngines{}
	name, title, ok := facts.VideoSetupModel()
	if !ok {
		t.Skip("no reviewed video engine on this platform")
	}
	download, need, presets := facts.VideoSetupNeeds()
	want := []gateway.PresetTime{{Size: "512x512", Frames: 25, Seconds: 160}, {Size: "1280x704", Frames: 121, Seconds: 903}}
	if name != "ltx-2.5" || title != "LTX-2.5" || download != 52_681_440_148 || need != 53<<30 || !slices.Equal(presets, want) {
		t.Fatalf("video offer %q %q download %d need %d presets %+v", name, title, download, need, presets)
	}
	pname, ptitle, _, _ := facts.PictureSetupModel(t.Context())
	if pname == name || ptitle == title {
		t.Fatalf("picture offer %q %q repeats the video offer", pname, ptitle)
	}
}
