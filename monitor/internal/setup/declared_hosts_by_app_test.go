package setup

import (
	"slices"
	"testing"
)

// An app's declared official program holds for a released integration of
// that app, with no Setup choice naming the app.
func TestDeclaredHostNeedsNoChoice(t *testing.T) {
	c := NewCatalog()
	c.IntegrationReleases = append(c.IntegrationReleases, IntegrationRelease{App: "fixture-agent"}, IntegrationRelease{App: "fixture-agent"})
	if apps := c.DeclaringApps(); !slices.Contains(apps, "fixture-agent") || len(slices.Compact(slices.Clone(apps))) != len(apps) {
		t.Fatalf("declaring apps = %v", apps)
	}
	for _, choice := range c.Choices {
		if choice.ID == "fixture-agent" {
			t.Fatal("the fixture app has a Setup choice")
		}
	}
	host := OfficialProgram{LocalAppData: "Programs/Fixture/fixture.exe", Signer: "authenticode-dn-sha256:00"}
	got, ok := c.WithDeclaredHosts(map[AppID]OfficialProgram{"fixture-agent": host}).OfficialProgram("fixture-agent")
	if !ok || got != host {
		t.Fatalf("official program = %+v %v", got, ok)
	}
	if _, ok := c.OfficialProgram("fixture-agent"); ok {
		t.Fatal("the catalog without declarations has an official program")
	}
}
