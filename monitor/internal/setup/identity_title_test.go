package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// retitled is c with every choice and component title changed, as a release
// that renames its packages for a person makes it.
func retitled(c Catalog) Catalog {
	c.Choices = append([]Choice(nil), c.Choices...)
	c.Components = append([]Component(nil), c.Components...)
	for i := range c.Choices {
		c.Choices[i].Title += " (renamed)"
	}
	for i := range c.Components {
		c.Components[i].Title += " (renamed)"
	}
	return c
}

// A changed title keeps every identity Setup saved: each choice's plan ID is
// the same under the renamed catalogue. A plan this release saved with its
// packages installed stays installed with nothing to download when the
// person approves the renamed plan. The plans 0.9.0 and preview
// .4 saved open as the same history plans, by the identities they hold.
func TestARenamedPackageKeepsTheSavedPlanAndItsInstalledEngine(t *testing.T) {
	ctx := context.Background()
	old := machineGraphics
	t.Cleanup(func() { machineGraphics = old })
	machineGraphics = func() ([]string, error) { return []string{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`}, nil }
	current := catalogForTarget("windows", "amd64")
	renamed := retitled(current)

	for _, choice := range current.Choices {
		was, err := current.Plan([]AppID{choice.ID})
		if err != nil {
			continue
		}
		now, err := renamed.Plan([]AppID{choice.ID})
		if err != nil || now.ID != was.ID || now.CatalogSHA256 != was.CatalogSHA256 {
			t.Errorf("renaming the packages changed the %s plan identity: %s, was %s (%v)", choice.ID, now.ID, was.ID, err)
		}
	}
	var saved Plan
	for _, choice := range current.Choices {
		plan, err := current.Plan([]AppID{choice.ID})
		packaged := err == nil && len(plan.Components) > 0
		for _, component := range plan.Components {
			packaged = packaged && component.Artifact != nil
		}
		if packaged {
			saved = plan
			break
		}
	}
	if saved.ID == "" {
		t.Fatal("no choice of this catalogue has its every package")
	}
	effects := map[string]Effect{}
	for _, component := range saved.Components {
		effects[component.ID] = Effect{Phase: Installed}
	}
	raw, err := json.Marshal(State{Plan: saved, ApprovedPlanID: saved.ID, Effects: effects, Configuration: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "setup", "plan.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := Journal{Path: path, catalogOverride: &renamed}

	next, err := renamed.Plan(saved.Selected)
	if err != nil {
		t.Fatal(err)
	}
	state, err := journal.SavePlan(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	for _, component := range saved.Components {
		if got := state.Effects[component.ID]; got.Phase != Installed {
			t.Errorf("%s after the rename: %+v, want installed with nothing to download", component.ID, got)
		}
	}

	for _, file := range []string{"plan-0.9.0.json", "plan-0.9.1-preview4.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		var plan Plan
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		history := writeHalfDonePlan(t, plan)
		history.catalogOverride = &renamed
		status, err := NewRunner(history, &fakeTransfer{}).Status(ctx)
		if err != nil || status.Plan.ID != plan.ID {
			t.Errorf("%s under renamed packages: %+v, %v", file, status.Plan.ID, err)
		}
	}
}
