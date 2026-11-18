package main

import (
	"context"
	"errors"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Connect enrolls the installed helper, also for a connected agent whose
// kept helper is an old per-user copy: the vendor entry it writes then
// starts the installed helper. Without an installed helper it fails and
// picks no other image.
func TestConnectEnrollsOnlyTheKeptOrInstalledHelper(t *testing.T) {
	for _, connected := range []bool{false, true} {
		image, err := agentConnectionImage(t.Context(), connected, agentImageSteps{
			installed: func(context.Context) (heldAgentImage, error) {
				return &claudePanelFixtureImage{program: "installed"}, nil
			},
			kept: func(context.Context) (heldAgentImage, error) { return &claudePanelFixtureImage{program: "kept"}, nil },
		})
		want := "installed"
		if err != nil || image.Program() != want {
			t.Fatal(connected, image, err)
		}
	}
	missing := errors.New("the installed helper is unavailable")
	image, err := agentConnectionImage(t.Context(), true, agentImageSteps{
		installed: func(context.Context) (heldAgentImage, error) { return nil, missing },
		kept:      func(context.Context) (heldAgentImage, error) { return nil, setup.ErrAgentNotEnrolled },
	})
	if image != nil || !errors.Is(err, missing) {
		t.Fatal(image, err)
	}
}

// With per-user helper copies, as on macOS and Linux, a missing installed
// helper falls back to a new copy of the installed gateway.
func TestConnectWithPerUserCopiesCreatesACopyWithoutAnInstalledHelper(t *testing.T) {
	image, err := agentConnectionImage(t.Context(), false, agentImageSteps{
		perUserCopy: true,
		installed:   func(context.Context) (heldAgentImage, error) { return nil, setup.ErrNoInstalledAgentImage },
		kept:        func(context.Context) (heldAgentImage, error) { return nil, errors.New("no kept helper") },
		stale:       func(context.Context, heldAgentImage) bool { return false },
		create:      func(context.Context) (heldAgentImage, error) { return &claudePanelFixtureImage{program: "copy"}, nil },
		review:      func(context.Context) (heldAgentImage, error) { return nil, errors.New("review") },
	})
	if err != nil || image.Program() != "copy" {
		t.Fatal(image, err)
	}
}

// The platform choice: Windows enrolls only the installed helper; macOS and
// Linux keep the per-user copies.
func TestConnectPlatformChoosesPerUserCopiesOffWindows(t *testing.T) {
	for goos, want := range map[string]bool{"windows": false, "linux": true, "darwin": true} {
		if got := agentPerUserCopies(goos); got != want {
			t.Fatalf("%s: per-user copies %t, want %t", goos, got, want)
		}
	}
}

// A connected agent without an installed helper keeps its enrolled helper.
func TestConnectKeepsTheKeptHelperWithoutAnInstalledOne(t *testing.T) {
	image, err := agentConnectionImage(t.Context(), true, agentImageSteps{
		installed: func(context.Context) (heldAgentImage, error) { return nil, setup.ErrNoInstalledAgentImage },
		kept:      func(context.Context) (heldAgentImage, error) { return &claudePanelFixtureImage{program: "kept"}, nil },
	})
	if err != nil || image.Program() != "kept" {
		t.Fatal(image, err)
	}
}
