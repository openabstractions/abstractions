package main

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// errMessageStartRecipeCannotStart marks a registered recipe that is missing
// or does not parse. Reading it again gives the same answer.
var errMessageStartRecipeCannotStart = errors.New("message start: recipe cannot start")

// recipeCannotStartError keeps the cause's text and matches
// errMessageStartRecipeCannotStart.
type recipeCannotStartError struct{ cause error }

func (e recipeCannotStartError) Error() string { return e.cause.Error() }
func (e recipeCannotStartError) Unwrap() []error {
	return []error{e.cause, errMessageStartRecipeCannotStart}
}

func recipeCannotStart(cause error) error { return recipeCannotStartError{cause: cause} }

// messageStartRecipeForm is the recipe's start target computed from the
// registered recipe alone, as earlier releases bound start permits to it.
// Only a missing recipe or one that does not parse has no form.
func messageStartRecipeForm(session func() (string, error)) func(context.Context, wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
	return func(_ context.Context, descriptor wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		if descriptor.Activation == nil {
			return applicationMessageStartRequest{}, recipeCannotStart(errors.New("message start: recipe unavailable"))
		}
		profile, err := startprofile.Parse(descriptor.Activation.Arguments)
		if err != nil {
			return applicationMessageStartRequest{}, recipeCannotStart(err)
		}
		current, err := session()
		if err != nil {
			return applicationMessageStartRequest{}, err
		}
		return applicationMessageStartRequest{Session: current, Context: profile.Context, ProfileFingerprint: profile.Fingerprint(descriptor.Program),
			PermitRecipe: profile.PermitFingerprint(descriptor.Program)}, nil
	}
}
