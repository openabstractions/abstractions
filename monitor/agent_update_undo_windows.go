package main

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// settleRetainedAgentUpdate ends a retained update that a 0.9.0 install
// left staged and this program no longer publishes. It goes with the first
// release that no longer updates from 0.9.0. It holds each staged copy and
// removes it; the enrollment, its helper and its permissions
// stay as they are. A copy already gone counts as settled. Any other failure,
// such as a copy another program holds, is returned so the update waits and
// is settled at a later pass.
func settleRetainedAgentUpdate(ctx context.Context, api *applications.ApplicationsClient, retained applications.AgentUpdateResult) error {
	for _, capture := range retained.StagedImages {
		var party setup.AgentParty
		for _, known := range knownAgentHelperParties() {
			if capture.Application == "oa-"+string(known.party)+"-integration" {
				party = known.party
			}
		}
		if party == "" {
			return errors.New("retained update member unknown")
		}
		if _, err := os.Lstat(capture.Program); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		read, err := api.ReadAgentEnrollment(capture.Application)
		if err != nil {
			return err
		}
		if read.Enrollment == nil || read.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
			return errors.New("retained update enrollment unavailable")
		}
		entry := *read.Enrollment
		verify := func(ctx context.Context, program, _ string) error {
			now, err := api.ReadAgentEnrollment(entry.Application)
			if err != nil {
				return err
			}
			if now.Enrollment == nil || now.Enrollment.Revision != entry.Revision || program != entry.Program {
				return errors.New("retained update enrollment changed")
			}
			return ctx.Err()
		}
		stage, err := setup.HoldRetainedAgentUpdate(ctx, panelMachine(), party, entry.Program, capture.Program, capture.FileKey, verify)
		if err != nil {
			return err
		}
		if err := stage.Discard(); err != nil {
			return err
		}
	}
	return nil
}

// agentStagedCopiesSettled reports a retained update none of whose staged
// copies is left: settleRetainedAgentUpdate removed them, so nothing is left
// for the person to finish.
func agentStagedCopiesSettled(retained applications.AgentUpdateResult) bool {
	for _, capture := range retained.StagedImages {
		if _, err := os.Lstat(capture.Program); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return len(retained.StagedImages) > 0
}
