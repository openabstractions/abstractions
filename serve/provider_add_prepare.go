package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// holdRegistrationProgram opens a typed registration's program image on
// Windows, sharing no write or delete, and keeps it open until the write.
// The program the caller checked before handing the spec over is then the
// image the registry reads. Elsewhere it holds nothing and answers nil.
func holdRegistrationProgram(ctx context.Context, spec registration.RegistrationSpec) (*oasetup.HeldApplicationManifest, error) {
	if runtime.GOOS != "windows" || spec.Program == "" || len(spec.Providers) == 0 {
		return nil, nil
	}
	held, err := openRegistryProgramImage(ctx, fileid.Self, spec.Program)
	if err != nil {
		return nil, fmt.Errorf("hold the registered program: %w", err)
	}
	return held, nil
}

// packageOfProgram is the engine package whose provider program is
// program: the file of the package's engines.tsv program name in the
// runtime's tools folder, compared by file identity with links refused, as
// the runtime binds offer recipes (offerPackage). A file of the same name
// elsewhere names no package. It answers "" when none matches.
func packageOfProgram(ctx context.Context, program string) string {
	tools := packageToolsFolder()
	if tools == "" || program == "" || !filepath.IsAbs(program) {
		return ""
	}
	strict := fileid.Options{Links: fileid.RefuseLinks}
	declared, err := fileid.Open(ctx, fileid.Self, program, strict)
	if err != nil {
		return ""
	}
	defer declared.Close()
	if info, err := declared.File().Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	programs := enginePackagePrograms()
	ids := slices.Sorted(maps.Keys(programs))
	for _, id := range ids {
		installed, err := fileid.Open(ctx, fileid.Self, filepath.Join(tools, programs[id]), strict)
		if err != nil {
			continue
		}
		same := declared.FileID().Equal(installed.FileID())
		installed.Close()
		if same {
			return id
		}
	}
	return ""
}

// packageToolsFolder is the folder of the running openabstractions program,
// the tools folder engine packages install their provider programs in.
// Tests replace it.
var packageToolsFolder = func() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(self)
}

// prepareProviderFacets gives each provider facet of a typed registration
// the defaults every provider gets: a gpu package's provider with no card,
// npu or memory resource names card:0, the resource table's first card, and
// a model an offer of the program's package names gets that offer's recipe.
// The runtime still binds offer recipes to the package's installed program
// alone.
func prepareProviderFacets(ctx context.Context, spec *registration.RegistrationSpec) {
	id := packageOfProgram(ctx, spec.Program)
	if id == "" {
		return
	}
	manifest, _ := product.CatalogEnginePackage(id)
	device := enginePackageResource(manifest)
	for i := range spec.Providers {
		facet := &spec.Providers[i]
		held := slices.ContainsFunc(facet.Resources, func(r string) bool {
			return strings.HasPrefix(r, "card:") || strings.HasPrefix(r, "npu:") || r == resourceMemory
		})
		if !held && strings.HasPrefix(device, "card:") {
			facet.Resources = append(facet.Resources, device)
		}
		attachPackageRecipes(facet, id)
	}
}

// keepEarlierRecipes keeps, for each submitted provider facet, what the
// registration's facet of the same name carried that the submitted one does
// not: its engines, and the recipe of each model it still serves and gives
// no recipe for.
func keepEarlierRecipes(current, submitted []registration.ProviderFacet) {
	for i := range submitted {
		next := &submitted[i]
		j := slices.IndexFunc(current, func(f registration.ProviderFacet) bool { return f.Name == next.Name })
		if j < 0 {
			continue
		}
		prior := current[j]
		for _, fact := range prior.Engines {
			if !slices.ContainsFunc(next.Engines, func(e registration.EngineFact) bool { return e.ID == fact.ID }) {
				next.Engines = append(next.Engines, fact)
			}
		}
		for _, recipe := range prior.Recipes {
			if slices.ContainsFunc(next.Recipes, func(r registration.ModelRecipe) bool { return r.Model == recipe.Model }) {
				continue
			}
			scope := slices.DeleteFunc(slices.Clone(recipe.Modalities), func(modality string) bool {
				return !slices.Contains(next.Models, registration.ScopedModel{Model: recipe.Model, Modality: modality})
			})
			if len(scope) != 0 {
				recipe.Modalities = scope
				next.Recipes = append(next.Recipes, recipe)
			}
		}
	}
}

// readsContent reports a registration a provider of which residency lends
// to by what it serves (residencyLendsToDeclaration).
func readsContent(spec registration.RegistrationSpec) bool {
	return slices.ContainsFunc(spec.Providers, func(f registration.ProviderFacet) bool { return residencyLendsToDeclaration(f.Services) })
}

// residencyLendsFirst names program among the borrowers of a declared
// residency before the registration that makes it one is written, when
// residency lends to it (residencyLendsTo, the folder of residencyd). The
// returned undo restores residency's earlier line; the caller runs it when
// the registration is not written. A residency it leaves unchanged gives a
// nil undo.
func residencyLendsFirst(ctx context.Context, machine *client.Machine, program string) (func(context.Context) error, error) {
	registry, err := machine.ResolveRegistryV2(ctx, client.Requirements{})
	if err != nil {
		return nil, err
	}
	page, err := registry.WithContext(ctx).DeclarationsPinned()
	if err != nil || page.Outcome != wire.DeclarationListOutcomePage {
		return nil, errors.Join(err, fmt.Errorf("declarations: %s", page.Outcome))
	}
	for _, entry := range page.Declarations {
		d := entry.State.Declaration
		if d.Name != residencyName || !residencyLendsTo(program, filepath.Dir(filepath.Clean(d.Program))) {
			continue
		}
		earlier := d.Arguments
		next := withBorrower(earlier, program)
		if len(next) == len(earlier) {
			return nil, nil
		}
		replace := func(ctx context.Context, revision string, arguments []string) (string, error) {
			d.Arguments = arguments
			change, err := registry.WithContext(ctx).ReplacePinned(revision, wire.PinnedDeclaration{Declaration: d, SupportedExtensions: entry.SupportedExtensions, RemoteServerKeySHA256: entry.RemoteServerKeySHA256})
			if err == nil && change.Outcome != wire.DeclarationEditOutcomeApplied {
				err = fmt.Errorf("residency's borrowers: %s %s", change.Outcome, change.Reason)
			}
			return change.Revision, err
		}
		revision, err := replace(ctx, page.Revision, next)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context) error {
			_, err := replace(ctx, revision, earlier)
			return err
		}, nil
	}
	return nil, nil
}
