package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// openMessageStartImage holds the recipe's program as the platform's start
// admits it and requires the hold to be the program the request named.
func openMessageStartImage(ctx context.Context, request applicationMessageStartRequest) (oasetup.OwnedApplicationImage, error) {
	held, err := openMessageStartHeld(ctx, request.Program)
	if err != nil {
		return oasetup.OwnedApplicationImage{}, err
	}
	if held.Key != request.ProgramKey || !oasetup.SamePrograms(held.Program, request.Program) {
		return oasetup.OwnedApplicationImage{}, errors.Join(errors.New("message start: held image changed"), held.Close())
	}
	return held.OwnedImage(), nil
}
