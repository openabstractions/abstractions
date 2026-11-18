package main

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// recipeStartStandIn is a test's start hook: it starts a registered recipe
// that approve accepts, in the person's desktop session and the recipe's own
// folders.
func recipeStartStandIn(approve func(context.Context, wire.ApplicationDescriptor, startprofile.Profile) error) func(context.Context, wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
	if approve == nil {
		return nil
	}
	return func(ctx context.Context, descriptor wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		if descriptor.Activation == nil {
			return applicationMessageStartRequest{}, recipeCannotStart(errors.New("message start: recipe unavailable"))
		}
		profile, err := startprofile.Parse(descriptor.Activation.Arguments)
		if err != nil {
			return applicationMessageStartRequest{}, recipeCannotStart(err)
		}
		if err = approve(ctx, descriptor, profile); err != nil {
			return applicationMessageStartRequest{}, err
		}
		session, err := messageStartNativeSession()
		if err != nil {
			return applicationMessageStartRequest{}, err
		}
		folders := make([]fileid.FileID, 0, 2)
		for _, path := range []string{profile.Folder, profile.StateDir} {
			folder, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
			if err != nil || !folder.IsDir() {
				return applicationMessageStartRequest{}, errors.New("message start: approved folder unavailable")
			}
			folders = append(folders, folder)
		}
		return applicationMessageStartRequest{Session: session, Context: profile.Context, ProfileFingerprint: profile.Fingerprint(descriptor.Program), PermitRecipe: profile.PermitFingerprint(descriptor.Program), Validate: func(ctx context.Context) error {
			current, err := messageStartNativeSession()
			if err != nil {
				return err
			}
			if current != session {
				return errMessageStartIneligible
			}
			if err = approve(ctx, descriptor, profile); err != nil {
				return err
			}
			for i, path := range []string{profile.Folder, profile.StateDir} {
				current, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
				if err != nil {
					return err
				}
				if !current.IsDir() || !current.Equal(folders[i]) {
					return errMessageStartIneligible
				}
			}
			return ctx.Err()
		}}, nil
	}
}
