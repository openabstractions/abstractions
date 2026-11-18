package setup

import (
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// unpinnedAppsCatalog is the windows/amd64 release catalog without the
// shared PyTorch component, whatever the embedded pins document lists.
func unpinnedAppsCatalog() Catalog {
	return withoutSharedTorch(catalogForTarget("windows", "amd64"))
}

// standInHome points Setup's per-user folders at a temporary folder, so no
// test installs on this account, and returns the data folder Setup now
// resolves (CurrentHome's Data). Every test that installs into the person's
// folders calls this, so it starts from an empty folder of its own;
// personfolders.Under sets each platform's variables and makes the folders
// a real home has.
func standInHome(t *testing.T) string {
	t.Helper()
	person := t.TempDir()
	if err := personfolders.Under(person, t.Setenv); err != nil {
		t.Fatal(err)
	}
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	if !identity.Inside(home.Data, person) || !identity.Inside(home.Config, person) {
		t.Fatalf("Setup's per-user folders %+v stay outside the stand-in %s", home, person)
	}
	if err := os.MkdirAll(home.Data, 0o700); err != nil {
		t.Fatal(err)
	}
	return home.Data
}

func mustPlanOf(t *testing.T, c Catalog, selected ...AppID) Plan {
	t.Helper()
	plan, err := c.Plan(selected)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}
