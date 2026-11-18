package main

import (
	"context"
	"fmt"
	"log"
	"path/filepath"

	"github.com/openabstractions/abstraction-download/go/archive"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// setupMediaServer sets up the model host's picture server for each picture
// set whose files OA's picture store has or the download archive holds, and
// declares it through this Panel. A set the archive does not hold yet waits
// for the person's own picture setup.
func (p *servicePanel) setupMediaServer(ctx context.Context, home setup.Home, programs modelHostPrograms) error {
	for _, set := range setup.MediaSets() {
		m := setup.MediaServer{Set: set, ModelHost: programs.ModelHost, State: modelHostProviderState(home),
			Root:     filepath.Join(home.Data, "OA", "m", "pt"),
			Transfer: setup.PublicTransfer{},
			Run: func(ctx context.Context, args ...string) ([]byte, error) {
				return p.modelHostCommand(ctx, programs.ModelHost, args...)
			},
			Register: func(ctx context.Context, raw []byte) error {
				return p.modelHostRegister(ctx, raw)
			},
			Held: func(f setup.PinnedDownload) bool { return mediaArchiveHolds(ctx, f) },
		}
		switch err := m.Setup(ctx); err {
		case nil:
			log.Printf("model hosting: the picture server serves %s", set.Name)
		case setup.ErrMediaBundleMissing, setup.ErrMediaSetNotHeld:
			log.Printf("model hosting: the picture server is not set up for %s: %v", set.Name, err)
		default:
			return fmt.Errorf("%s: %w", set.Name, err)
		}
	}
	return nil
}

// mediaArchiveHolds reports whether the download archive lists a copy of
// the file, after one look at it that ends with ctx.
func mediaArchiveHolds(ctx context.Context, f setup.PinnedDownload) bool {
	dir, err := archive.StateFor("")
	if err != nil {
		return false
	}
	archive.UseState(dir)
	want := []archive.Want{{SHA256: f.SHA256, Bytes: f.Bytes}}
	if done := archive.LookFor(want); done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return archive.Holds(want)
}

// modelHostRegister writes one registration document of the model host's
// own names through this Panel's registry, as a plan's register step.
func (p *servicePanel) modelHostRegister(ctx context.Context, raw []byte) error {
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		return fmt.Errorf("the picture server's declaration could not be read: %w", err)
	}
	registry, err := modelHostPanelRegistry(ctx)
	if err != nil {
		return err
	}
	return applyModelHostPlan(ctx, registry, modelHostPlan{Steps: []modelHostPlanStep{{Op: "register", Spec: string(registration.EncodeRegistrationSpec(spec))}}})
}
