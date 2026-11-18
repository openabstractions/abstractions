package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
)

func TestDroppedRetiredStaysOutsideReturnedPackageEffects(t *testing.T) {
	f := newUpdateFixture(t, fixtureComponent, packageEntries(fixtureComponent, "2.0.0"))
	for _, phase := range []Phase{Requested, Verified, Staged, Checked, Installed} {
		f.advance(f.runner(), phase)
	}
	previous, err := f.journal.Load(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The receipt pin and its distinct historical metadata stay in order.
	// An unrelated component ID remains in custody without a display path.
	different := f.v1
	different.Signature = "different historical metadata"
	effect := previous.Effects[f.component]
	effect.Retired = append(effect.Retired, f.v1, different)
	previous.Effects[f.component] = effect
	previous.DroppedRetired = map[string][]Artifact{"unknown-fixture-component": {f.v1}}
	saveDroppedRetiredFixture(t, f.journal, previous)

	drop := mustPlanOf(t, f.journal.Catalog(), SelectionEngine)
	state, err := f.journal.SavePlan(f.ctx, drop)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]Artifact{
		f.component:                 {f.v1, different},
		"unknown-fixture-component": {f.v1},
	}
	if _, found := state.Effects[f.component]; found || !reflect.DeepEqual(state.DroppedRetired, want) {
		t.Fatalf("dropping a component changed retirement custody: %+v", state)
	}
	status, err := f.runner().Status(f.ctx)
	note := "Old Fixture package files were kept at " + f.root1 + ". They still use disk space."
	if err != nil || status.Ready || !slices.Equal(status.DroppedKeptFiles, []string{note}) ||
		status.NextAutomatic() != "lemonade-engine" {
		t.Fatalf("dropped files changed readiness, visibility or progress: %+v, %v", status, err)
	}

	unrelated := state.Effects["lemonade-engine"]
	if _, err := f.journal.Update(f.ctx, drop.ID, "lemonade-engine", unrelated, Effect{Phase: Failed, Reason: "fixture transfer ended"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := f.journal.Load(f.ctx)
	if err != nil || !reflect.DeepEqual(loaded.DroppedRetired, want) || loaded.Effects["lemonade-engine"].Phase != Failed {
		t.Fatalf("a journal writer lost dropped custody: %+v, %v", loaded, err)
	}
	for _, plan := range []Plan{previous.Plan, drop, previous.Plan} {
		state, err = f.journal.SavePlan(f.ctx, plan)
		if err != nil || !reflect.DeepEqual(state.DroppedRetired, want) || len(state.Effects[f.component].Retired) != 0 {
			t.Fatalf("dropping or bringing a component back changed custody: %+v, %v", state, err)
		}
	}
	if state.Effects[f.component].Phase != Pending || !f.installed(f.v1, f.root1) || !f.installed(f.v2, f.root2) {
		t.Fatal("retained records made a returning package ready or changed its files")
	}
	t.Run("a linked old folder stays out of the display", func(t *testing.T) {
		original := filepath.Join(filepath.Dir(f.root1), "fixture-original")
		if err := os.Rename(f.root1, original); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(original, f.root1); err != nil {
			t.Skipf("directory link unavailable in this fixture: %v", err)
		}
		status, err := f.runner().Status(f.ctx)
		if err != nil || len(status.DroppedKeptFiles) != 0 || !f.installed(f.v1, original) {
			t.Fatalf("the link was shown or affected package custody: %+v, %v", status.DroppedKeptFiles, err)
		}
	})
}

func TestDroppedRetiredWrongTypeAndRecordLimitKeepOldPlan(t *testing.T) {
	for _, name := range []string{"wrong type", "record limit"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			catalog := fixtureCatalog()
			journal := Journal{Path: filepath.Join(t.TempDir(), "plan.json"), catalogOverride: &catalog}
			initial := mustPlanOf(t, catalog, SelectionEngine)
			larger := mustPlanOf(t, catalog, SelectionEngine, fixtureApp)
			state, err := journal.SavePlan(ctx, initial)
			if err != nil {
				t.Fatal(err)
			}
			if name == "wrong type" {
				raw, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				raw = append(raw[:len(raw)-1], `,"dropped_retired":"not a map"}`...)
				if err := os.WriteFile(journal.Path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				state.DroppedRetired = map[string][]Artifact{"unknown-fixture-component": {{}}}
				raw, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				state.DroppedRetired["unknown-fixture-component"][0].Publisher = strings.Repeat("x", maxJournalBytes-len(raw)-1)
				saveDroppedRetiredFixture(t, journal, state)
				if _, err := journal.SavePlan(ctx, initial); err != nil {
					t.Fatalf("same in-budget plan could not be saved: %v", err)
				}
			}
			before, err := os.ReadFile(journal.Path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.SavePlan(ctx, larger); err == nil || name == "record limit" && !errors.Is(err, cas.ErrTooLarge) {
				t.Fatalf("invalid replacement accepted: %v", err)
			}
			after, err := os.ReadFile(journal.Path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("failed save changed the old plan and retired custody: %v", err)
			}
		})
	}
}

func saveDroppedRetiredFixture(t *testing.T, journal Journal, state State) {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
