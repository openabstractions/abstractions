package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// TestAnAdoptersDeclaredPictureNeedTicksTheRecommendedModel decodes core's
// copy of every shipped adopter connector's manifest (serve/testdata, which
// each adopter's test_core_copies.py keeps equal to its connector) through
// the registration schema. An enabled registration whose manifest declares an image
// ModelNeed is named in the overview's picture_needed_by, which the Catalog
// page reads to tick the recommended picture model; a pending or shadowed
// one is named nowhere.
func TestAnAdoptersDeclaredPictureNeedTicksTheRecommendedModel(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "serve", "testdata", "*-connector", "application-manifest.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("adopter manifests: %v %v", paths, err)
	}
	var rows []registrationwire.Registration
	var want []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := registrationwire.DecodeManifest(raw)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		rows = append(rows, registrationwire.Registration{State: registrationwire.StateEnabled, Spec: registrationwire.RegistrationSpec{
			Applications: []registrationwire.ApplicationFacet{{Name: manifest.Name, Manifest: *manifest}}}})
		if slices.ContainsFunc(manifest.Needs.Models, func(n registrationwire.ModelNeed) bool { return n.Modality == "image" }) {
			want = append(want, strings.TrimSpace(manifest.Title))
		}
	}
	if len(want) == 0 {
		t.Fatal("no shipped adopter declares an image ModelNeed")
	}
	slices.Sort(want)
	if got := declaredNeedTitles(rows, "image"); !slices.Equal(got, want) {
		t.Fatalf("declared picture needs = %v, want %v", got, want)
	}
	for i := range rows {
		rows[i].State = registrationwire.StatePendingApproval
	}
	if got := declaredNeedTitles(rows, "image"); len(got) != 0 {
		t.Fatalf("pending registrations declared %v", got)
	}

	previous := setupDeclaredNeeds
	t.Cleanup(func() { setupDeclaredNeeds = previous })
	setupDeclaredNeeds = func(_ context.Context, modality string) ([]string, error) {
		if modality != "image" {
			t.Fatalf("modality %q", modality)
		}
		return want, nil
	}
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	overview := readOverview(t, &servicePanel{setupJournal: &journal})
	if !slices.Equal(overview.PictureNeededBy, want) {
		t.Fatalf("overview picture_needed_by = %v, want %v", overview.PictureNeededBy, want)
	}
}
