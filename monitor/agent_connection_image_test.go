package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func TestConnectReplacesStaleHelperKeptAfterDisconnect(t *testing.T) {
	for _, tc := range []struct {
		connected, stale bool
		want             string
	}{{false, true, "replaced"}, {false, false, "kept"}, {true, true, "kept"}} {
		kept := &claudePanelFixtureImage{program: "kept"}
		image, err := agentConnectionImage(t.Context(), tc.connected, agentImageSteps{
			kept:  func(context.Context) (heldAgentImage, error) { return kept, nil },
			stale: func(context.Context, heldAgentImage) bool { return tc.stale },
			create: func(context.Context) (heldAgentImage, error) {
				return nil, errors.New("helper exists")
			},
			review: func(context.Context) (heldAgentImage, error) {
				return &claudePanelFixtureImage{program: "replaced"}, nil
			},
		})
		if err != nil || image.Program() != tc.want || kept.closed != (tc.want == "replaced") {
			t.Fatal(tc, image, err, kept.closed)
		}
	}
}

func TestConnectReviewsKeptHelperWithoutEnrollmentWithoutCreating(t *testing.T) {
	image, err := agentConnectionImage(t.Context(), false, agentImageSteps{
		kept: func(context.Context) (heldAgentImage, error) {
			return nil, fmt.Errorf("%w: fixture", setup.ErrAgentNotEnrolled)
		},
		create: func(context.Context) (heldAgentImage, error) {
			t.Fatal("Connect created over an existing helper")
			return nil, nil
		},
		review: func(context.Context) (heldAgentImage, error) {
			return &claudePanelFixtureImage{program: "reviewed"}, nil
		},
	})
	if err != nil || image.Program() != "reviewed" {
		t.Fatal(image, err)
	}
}
