//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// A change of only the hosted models of an installed package's record
// keeps its state when the person's own command, an operator caller, makes
// it. A program that is no operator changes no facet the installation
// placed: the edit is refused and the record stays as it was. A change of
// the package's program file carries nothing: the record waits for the
// person.
func TestHostedModelsCarryOnlyForThePersonsCommand(t *testing.T) {
	for _, c := range []struct {
		name     string
		operator bool
		changed  bool
		want     registration.State
	}{
		{"the person's command", true, false, registration.StateEnabled},
		{"a program with the provider-manage right", false, false, registration.StateEnabled},
		{"the person's command on a changed program file", true, true, registration.StatePendingApproval},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
			if !k.p.takePackageNamesOver(t.Context()) {
				t.Fatal("the package did not take the model host over")
			}
			key := identity.NormalizeSubjectProgram(k.program)
			row, ok := programRegistrationNow(k.run.d, key)
			if !ok || row.State != registration.StateEnabled || row.Source != registration.SourceInstallation {
				t.Fatalf("the moved record: %+v", row)
			}
			caller := filepath.Join(k.tools, "manager.exe")
			k.p.operatorCaller = func(program string) bool { return c.operator && identity.SamePathName(program, caller) }
			candidate := row
			spec, err := cloneRegistrationSpec(row.Spec)
			if err != nil {
				t.Fatal(err)
			}
			facet := &spec.Providers[0]
			facet.Models = append(facet.Models, registration.ScopedModel{Modality: "chat", Model: "added"})
			facet.Recipes = append(facet.Recipes, registration.ModelRecipe{Model: "added", Engine: facet.Engines[0].ID, Modalities: []string{"chat"},
				Objects: []registration.RecipeObject{{Role: "model", Store: "models", Object: "obj-added"}}})
			candidate.Spec, candidate.State = *spec, registration.StatePendingApproval
			image := k.run.d.v3.programSources[key]
			if c.changed {
				image.FileKey = strings.Repeat("1", len(image.FileKey))
			}
			out := k.run.d.editProgramRegistration(t.Context(), programRegistrationEdit(row.Revision, false, candidate, &image, caller, false, false, k.p))
			if applied := out.Outcome == registration.OutcomeApplied; applied != c.operator {
				t.Fatalf("the edit: %+v", out)
			}
			after, _ := programRegistrationNow(k.run.d, key)
			if after.State != c.want || (len(after.Spec.Providers[0].Recipes) > len(row.Spec.Providers[0].Recipes)) != c.operator {
				t.Fatalf("after the hosted-model change: state %s, recipes %+v", after.State, after.Spec.Providers[0].Recipes)
			}
			if c.changed && after.State != registration.StatePendingApproval {
				t.Fatalf("after the hosted-model change: state %s, recipes %+v", after.State, after.Spec.Providers[0].Recipes)
			}
		})
	}
}
