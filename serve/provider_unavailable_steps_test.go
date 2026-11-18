package main

import (
	"context"
	"errors"
	"os"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

type failingGeneration struct{}

func (failingGeneration) Read([]byte) (int, error) { return 0, errors.New("no random bytes") }

// A Declare answered unavailable names the generation, mask or write step
// that could not run, and the runtime reports the error behind it.
func TestAnUnavailableDeclareNamesItsLaterSteps(t *testing.T) {
	ctx := context.Background()
	t.Run("generation", func(t *testing.T) {
		r, caller := registryObserverFixture(t)
		var reported []error
		r.providers.report = func(err error) { t.Logf("runtime report: %v", err); reported = append(reported, err) }
		r.providers.generationSource = failingGeneration{}
		d := extensionDeclaration()
		file := providerFile{Version: providerFileVersion, Declaration: declarationOf(d), DeclaredBy: caller.Program}
		got := r.providers.add(r.DeclarationsPinned(ctx, caller).Revision, file)
		if got.Outcome != wire.DeclarationEditOutcomeUnavailable || got.Reason != "generation" || len(reported) == 0 {
			t.Fatalf("%+v %v", got, reported)
		}
	})
	t.Run("mask", func(t *testing.T) {
		r, caller := registryObserverFixture(t)
		var reported []error
		r.providers.report = func(err error) { t.Logf("runtime report: %v", err); reported = append(reported, err) }
		if r.providers.hostBindings == nil {
			r.providers.hostBindings = &runtimeHostBindings{}
		}
		d := extensionDeclaration()
		if err := writeAtomically(r.providers.disabledPath, []string{d.Name}); err != nil {
			t.Fatal(err)
		}
		file := providerFile{Version: providerFileVersion, Declaration: declarationOf(d), DeclaredBy: caller.Program}
		got := r.providers.addWith(r.DeclarationsPinned(ctx, caller).Revision, file, func(path string, base []byte, value any) error {
			if err := providerMutator(ctx, nil)(path, base, value); err != nil {
				return err
			}
			r.providers.hostBindings.current.Store(&hostBindingPublication{adopting: true})
			return nil
		})
		if got.Outcome != wire.DeclarationEditOutcomeUnavailable || got.Reason != "mask" || !errors.Is(errors.Join(reported...), errHostAdoptionActive) {
			t.Fatalf("%+v %v", got, reported)
		}
	})
	t.Run("write", func(t *testing.T) {
		r, caller := registryObserverFixture(t)
		var reported []error
		r.providers.report = func(err error) { t.Logf("runtime report: %v", err); reported = append(reported, err) }
		d := extensionDeclaration()
		added := r.DeclarePinned(ctx, caller, r.DeclarationsPinned(ctx, caller).Revision, wire.PinnedDeclaration{Declaration: d})
		if added.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatal(added)
		}
		next := r.providers.lookup(d.Name).file
		next.Declaration.Models = []string{"next"}
		failed := errors.New("write did not finish")
		got := r.providers.replaceWith(added.Revision, next, func(path string, _ []byte, _ any) error {
			if _, err := os.Stat(path); err != nil {
				return err
			}
			return failed
		})
		if got.Outcome != wire.DeclarationEditOutcomeUnavailable || got.Reason != "write" || !errors.Is(errors.Join(reported...), failed) {
			t.Fatalf("%+v %v", got, reported)
		}
	})
}
