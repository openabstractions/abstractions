//go:build windows

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// After the takeover of 0.9.0's pytorchd, every step a runtime start runs
// next lists both names at the package's program with the record's words
// and sets: the upkeep, the moved words, an installation pass and a second
// start's reading from disk. The listing is what the supervisor starts and
// the Registry shows, and it holds the person's off state.
func TestDiffusersPackageListsThePersonsWordsAfterEveryStartStep(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string
		want  registration.State
	}{{"enabled", "", registration.StateEnabled}, {"off", "disabled", registration.StateDisabled}} {
		t.Run(c.name, func(t *testing.T) {
			f := newPyTorchTakeover(t, pyTorchTakeoverCase{state: c.state})
			if !f.p.takePackageNamesOver(t.Context()) {
				t.Fatal("the Diffusers Image package did not take 0.9.0's pytorchd over")
			}
			f.listsThePersonsWords(t, "the takeover", c.want)
			if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, false); err != nil {
				t.Fatal(err)
			}
			f.listsThePersonsWords(t, "the upkeep", c.want)
			f.p.movePackageWords(t.Context())
			f.listsThePersonsWords(t, "the moved words", c.want)
			if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, true); err != nil {
				t.Fatal(err)
			}
			f.listsThePersonsWords(t, "an installation pass", c.want)
			f.run.start(t)
			f.listsThePersonsWords(t, "a second start", c.want)
			if f.p.takePackageNamesOver(t.Context()) {
				t.Fatal("the second start's takeover changed the registry")
			}
			if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, false); err != nil {
				t.Fatal(err)
			}
			f.listsThePersonsWords(t, "the second start's upkeep", c.want)
		})
	}
}

// listsThePersonsWords checks the registration and its listing of both
// names after step.
func (f *pyTorchTakeover) listsThePersonsWords(t *testing.T, step string, state registration.State) {
	t.Helper()
	next := identity.NormalizeSubjectProgram(f.program)
	row, ok := programRegistrationNow(f.run.d, next)
	if !ok || row.State != state {
		t.Fatalf("after %s: the package's registration is %+v %v, want %s", step, row.State, ok, state)
	}
	listed, _, _, err := f.run.d.programProviderSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, was := range f.before.Spec.Providers {
		want := append([]string{"serve", "--endpoint", "{endpoint}"}, withoutServeWords(was.Arguments[3:], takeoverDrops)...)
		i := slices.IndexFunc(row.Spec.Providers, func(p registration.ProviderFacet) bool { return p.Name == was.Name })
		if i < 0 {
			t.Fatalf("after %s: the registration lost %s", step, was.Name)
		}
		if got := row.Spec.Providers[i]; !slices.Equal(got.Arguments, want) || !slices.Equal(got.Models, was.Models) {
			t.Fatalf("after %s: %s registers\n%q %+v\nwant\n%q %+v", step, was.Name, got.Arguments, got.Models, want, was.Models)
		}
		var models []string
		for _, m := range was.Models {
			models = append(models, m.Modality+":"+m.Model)
		}
		j := slices.IndexFunc(listed, func(p providerFile) bool { return p.Declaration.Name == was.Name })
		if j < 0 {
			t.Fatalf("after %s: %s is not listed", step, was.Name)
		}
		got := listed[j]
		if !product.SameProgram(got.Declaration.Program, f.program) || !slices.Equal(got.Declaration.Arguments, want) || !slices.Equal(got.Declaration.Models, models) {
			t.Fatalf("after %s: %s lists at %s\n%q %q\nwant\n%q %q", step, was.Name, got.Declaration.Program, got.Declaration.Arguments, got.Declaration.Models, want, models)
		}
		if got.Disabled != (state == registration.StateDisabled) {
			t.Fatalf("after %s: %s lists disabled=%v (%s), the registration is %s", step, was.Name, got.Disabled, got.disabledWhy, state)
		}
	}
}

// listsTheRegisteredWords checks that every provider the registry lists
// carries the line and the models of its registration's facet.
func listsTheRegisteredWords(t *testing.T, d *applicationDirectory, step string) {
	t.Helper()
	listed, _, _, err := d.programProviderSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range listed {
		if file.RegistrationKey == "" {
			continue
		}
		row, ok := programRegistrationNow(d, file.RegistrationKey)
		if !ok {
			continue
		}
		i := slices.IndexFunc(row.Spec.Providers, func(p registration.ProviderFacet) bool { return p.Name == file.Declaration.Name })
		if i < 0 {
			continue
		}
		facet := row.Spec.Providers[i]
		want := providerFacetCompatibility(row.Spec.Program, facet).Declaration
		got := file.Declaration
		same := product.SameProgram(got.Program, want.Program) && slices.Equal(got.Arguments, want.Arguments) && got.Endpoint == want.Endpoint &&
			slices.Equal(got.Contracts, want.Contracts) && slices.Equal(got.Guarantees, want.Guarantees) && slices.Equal(got.Resources, want.Resources) &&
			slices.Equal(append([]string{}, got.Models...), want.Models) && slices.Equal(got.SupportedExtensions, want.SupportedExtensions) && got.Activation == want.Activation
		if !same {
			t.Fatalf("after %s: %s lists\n%+v\nits registration holds\n%+v", step, got.Name, got, want)
		}
		if file.ProviderFacet == nil || !reflect.DeepEqual(file.ProviderFacet.Recipes, facet.Recipes) {
			t.Fatalf("after %s: %s lists other recipes than its registration holds", step, got.Name)
		}
	}
}

// The llama.cpp package's takeover of a 0.9.0 model host, the
// stable-diffusion.cpp package's takeover of its picture and video names,
// and a later update of the llama.cpp package whose own line changed each
// list the person's words at every step of a start and after a second
// start.
func TestPackageTakeoversListThePersonsWords(t *testing.T) {
	t.Run("llama.cpp", func(t *testing.T) {
		c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
		if !c.p.takePackageNamesOver(t.Context()) {
			t.Fatal("the package did not take the model host over")
		}
		c.listsThroughAStart(t)
		facet := facetOf(t, c, c.program, modelHostName)
		if !slices.Contains(facet.Arguments, "--threads=4") || slices.Contains(facet.Arguments, "--state") || len(facet.Models) == 0 {
			t.Fatalf("the person's words are gone: %q %+v", facet.Arguments, facet.Models)
		}
	})
	t.Run("llama.cpp with four hosted models", func(t *testing.T) {
		c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, withFourHostedModels)
		if !c.p.takePackageNamesOver(t.Context()) {
			t.Fatal("the package did not take the model host over")
		}
		c.listsThroughAStart(t)
		listed, _, _, err := c.run.d.programProviderSnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(listed, func(f providerFile) bool { return f.Declaration.Name == modelHostName })
		if i < 0 {
			t.Fatal("modelhost is not listed")
		}
		got := listed[i].Declaration
		if !product.SameProgram(got.Program, c.program) {
			t.Fatalf("modelhost lists at %s", got.Program)
		}
		for _, model := range []string{"qwen", "gemma", "phi", "mistral"} {
			if !slices.Contains(got.Models, "chat:"+model) {
				t.Fatalf("the listed models lost %s: %q", model, got.Models)
			}
		}
		for _, word := range []string{"--ctx-size=8192", "--threads=4"} {
			if !slices.Contains(got.Arguments, word) {
				t.Fatalf("the started line lost %s: %q", word, got.Arguments)
			}
		}
		if slices.Contains(got.Arguments, "--state") {
			t.Fatalf("the started line keeps the old host's --state: %q", got.Arguments)
		}
	})
	t.Run("stable-diffusion.cpp", func(t *testing.T) {
		c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true, withPictureServer(t))
		sd := placeSdPackage(t, c.tools)
		standingPackageImage = func(candidate string, _ bool) bool {
			return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
		}
		integrationMachineCheck = func(string) error { return nil }
		c.p.discoverInstallation(t.Context())
		c.listsThroughAStart(t)
		if media := facetOf(t, c, sd, "modelhost-media"); len(media.Models) == 0 || len(media.Arguments) <= 3 {
			t.Fatalf("modelhost-media lost the picture set: %q %+v", media.Arguments, media.Models)
		}
		if video := facetOf(t, c, sd, "modelhost-video"); !slices.Contains(video.Arguments, "--video-model") {
			t.Fatalf("modelhost-video lost the video set: %q", video.Arguments)
		}
	})
	t.Run("a later update", func(t *testing.T) {
		c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
		if !c.p.takePackageNamesOver(t.Context()) {
			t.Fatal("the package did not take the model host over")
		}
		c.listsThroughAStart(t)
		was := facetOf(t, c, c.program, modelHostName)
		// The update's package adds a word to its own line.
		path := filepath.Join(filepath.Dir(c.program), packageDeclarationFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := registration.DecodeRegistrationSpec(raw)
		if err != nil {
			t.Fatal(err)
		}
		spec.Providers[0].Arguments = []string{"serve", "--endpoint", "{endpoint}", "--quiet"}
		encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		c.listsThroughAStart(t)
		got := facetOf(t, c, c.program, modelHostName)
		want := append([]string{"serve", "--endpoint", "{endpoint}", "--quiet"}, withoutServeWords(was.Arguments[3:], takeoverDrops)...)
		if !slices.Equal(got.Arguments, want) || !slices.Equal(got.Models, was.Models) {
			t.Fatalf("after the update:\n%q %+v\nwant\n%q %+v", got.Arguments, got.Models, want, was.Models)
		}
	})
}

// listsThroughAStart runs the steps a start runs after the takeover and a
// second start, checking the listing after each.
func (c *carriedTakeover) listsThroughAStart(t *testing.T) {
	t.Helper()
	listsTheRegisteredWords(t, c.run.d, "the takeover")
	if err := c.p.discoverProviderRegistrations(t.Context(), c.run.d, false); err != nil {
		t.Fatal(err)
	}
	listsTheRegisteredWords(t, c.run.d, "the upkeep")
	c.p.movePackageWords(t.Context())
	listsTheRegisteredWords(t, c.run.d, "the moved words")
	c.p.discoverInstallation(t.Context())
	listsTheRegisteredWords(t, c.run.d, "an installation pass")
	c.run.start(t)
	c.p.discoverInstallation(t.Context())
	listsTheRegisteredWords(t, c.run.d, "a second start")
}

// withFourHostedModels gives the 0.9.0 model host record four hosted
// models, each with its content pin, and a context size, as a person's
// model host after a few Get clicks holds them.
func withFourHostedModels(text string) string {
	pin := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	text = strings.Replace(text, `"gemma=models/obj-gemma"`, `"gemma=models/obj-gemma", "--model-content", "models/obj-gemma=`+pin("b")+`",
      "--model", "phi=models/obj-phi", "--model-content", "models/obj-phi=`+pin("c")+`",
      "--model", "mistral=models/obj-mistral", "--model-content", "models/obj-mistral=`+pin("d")+`",
      "--engine-arg", "--ctx-size=8192"`, 1)
	var models []string
	for _, model := range []string{"phi", "mistral"} {
		for _, modality := range []string{"chat", "embed"} {
			models = append(models, `{"modality": "`+modality+`", "model": "`+model+`"}`)
		}
	}
	return strings.Replace(text, "\n     ],\n     \"required_extensions\"", ",\n"+strings.Join(models, ",\n")+"\n     ],\n     \"required_extensions\"", 1)
}
