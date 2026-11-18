package setup

import (
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// The runtime's release table is the build's copy of Setup's: the same core
// version and the same entries.
func TestRuntimeReleaseTableIsSetupsCopy(t *testing.T) {
	pins, err := parseAdopterAssets(adopterAssetsJSON)
	if err != nil {
		t.Fatal(err)
	}
	core, table := releases.Table()
	want := sharedReleases(pins.Integrations)
	if core != pins.ReleaseTag[1:] || len(table) != len(want) {
		t.Fatalf("runtime table %s %d entries, Setup's %s %d: run release/integration_catalog.py", core, len(table), pins.ReleaseTag, len(want))
	}
	for i := range want {
		if table[i].UpgradeCode != want[i].UpgradeCode || table[i].Version != want[i].Version || table[i].App != want[i].App ||
			table[i].MinCore != want[i].MinCore || table[i].CoreBelow != want[i].CoreBelow || table[i].Title != want[i].Title || table[i].Installable != want[i].Installable ||
			!slices.Equal(table[i].Contracts, want[i].Contracts) {
			t.Fatalf("entry %d differs: runtime %+v, Setup %+v", i, table[i], want[i])
		}
	}
}
