//go:build windows

package main

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// An engine whose recipes change after its supervisor started, with the
// same model list and so the same binding, passes its program check: the
// supervisor follows the recipes the record holds. It does so after two
// edits in a row and after an edit made while a check runs.
func TestARecipeEditAfterTheStartKeepsTheEngineReady(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	prepareSavedProviderFixture(t, r, run)
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	r.providers.principal = principal
	const model = "flux2-klein-4b-compact"
	spec := registry3Candidate(t, "recipe-edit-test").Spec
	spec.Program = program
	facet := &spec.Providers[0]
	facet.Services = []string{inference.ImageContract}
	facet.Models = []registration.ScopedModel{{Modality: "image", Model: model}}
	facet.Engines = []registration.EngineFact{{ID: "fixture-engine", Name: "Fixture Engine"}}
	if registered := r.registerProgram(run.ctx, caller, "", true, spec, fileid.Self); registered.Outcome != registration.OutcomeApplied {
		t.Fatal(registered)
	}
	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	question := programKeepQuestion(t, run, key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	p := r.providers
	name := facet.Name
	s := p.lookup(name)
	if s == nil || !checksSavedProviderImage(s.file) {
		t.Fatal("the kept engine has no supervisor with a saved image")
	}
	if why := s.checkRouteImage(run.ctx); why != "" {
		t.Fatalf("the kept engine before any recipe edit: %q", why)
	}
	binding := s.file.bindingID()
	edits := 0
	editRecipe := func(ctx context.Context) {
		edits++
		object := "fixture-object-" + strconv.Itoa(edits)
		writeRecipeAlone(t, ctx, p, run.d, key, registration.ModelRecipe{Model: model, Engine: "fixture-engine", Modalities: []string{"image"},
			Objects: []registration.RecipeObject{{Role: "weights", Store: "fixture-store", Object: object}}})
	}
	ready := func(when string) {
		t.Helper()
		if now := p.lookup(name); now != s {
			t.Fatalf("%s: the supervisor was replaced", when)
		}
		if s.file.bindingID() != binding {
			t.Fatalf("%s: a recipe edit changed the binding", when)
		}
		if why := s.checkRouteImage(run.ctx); why != "" {
			t.Fatalf("%s: the program check reads %q", when, why)
		}
		route := router.New(p.nativeInferenceHosts()...)
		pick, _, err := route.RouteContext(run.ctx, router.Request{Profile: router.ProfileImage, Model: model, Fresh: true})
		if err != nil || pick.Host != name {
			t.Fatalf("%s: the route picks %+v, %v", when, pick, err)
		}
	}
	editRecipe(run.ctx)
	ready("after the first recipe edit")
	editRecipe(run.ctx)
	ready("after the second recipe edit")

	checked := make(chan string, 1)
	go func() { checked <- s.checkRouteImage(run.ctx) }()
	editRecipe(run.ctx)
	select {
	case <-checked:
	case <-run.ctx.Done():
		t.Fatal("the check that ran during the edit did not end")
	}
	ready("after an edit made while a check ran")
}

// writeRecipeAlone replaces the recipes of key's first provider facet with
// recipe and writes the record as the held-offer pass writes it: a new
// revision, the approval moved along with it, and the host permits kept.
// Then it projects the registrations, as that pass does.
func writeRecipeAlone(t *testing.T, ctx context.Context, p *runtimeProviders, d *applicationDirectory, key string, recipe registration.ModelRecipe) {
	t.Helper()
	change := d.editProgramRegistrationWithEffects(ctx, nil, programRegistrationEffects{hostCarryKeys: []string{key}}, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(key)
		if !ok {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		spec, err := s.programSpec(ctx, key, entries)
		if err != nil {
			return registration.Change{}, err
		}
		edited, err := cloneRegistrationSpec(spec)
		if err != nil {
			return registration.Change{}, err
		}
		next := cloneProviderFacet(edited.Providers[0])
		next.Recipes = []registration.ModelRecipe{recipe}
		edited.Providers[0] = next
		if reason := registrationSpecValid(*edited); reason != "" {
			t.Errorf("the edited recipe is invalid: %s", reason)
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		if approval, ok := s.programApprovals[key]; ok && approval.Revision == record.Revision {
			s.programApprovals = maps.Clone(s.programApprovals)
			approval.Revision = revision
			s.programApprovals[key] = approval
		}
		record.Revision = revision
		s.keepProgramShape(key, record, *edited)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if change.Outcome != registration.OutcomeApplied {
		t.Fatalf("writing the recipe: %+v", change)
	}
	p.refreshProgramRegistrations(ctx)
	files, _, _, err := d.programProviderSnapshot(ctx)
	if err != nil || !slices.ContainsFunc(files, func(f providerFile) bool {
		return f.RegistrationKey == key && f.ProviderFacet != nil && slices.ContainsFunc(f.ProviderFacet.Recipes, func(r registration.ModelRecipe) bool {
			return slices.Equal(r.Objects, recipe.Objects)
		})
	}) {
		t.Fatalf("the registry does not serve the written recipe: %v", err)
	}
}
