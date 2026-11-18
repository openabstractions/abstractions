package main

import (
	"context"
	"errors"
)

// openMessageStartImage holds the recipe's program as the platform's start
// admits it and requires the hold to be the program the request named.
func openMessageStartImage(ctx context.Context, request applicationMessageStartRequest) (ownedApplicationImage, error) {
	held, err := openMessageStartHeld(ctx, request.Program)
	if err != nil {
		return ownedApplicationImage{}, err
	}
	if held.key != request.ProgramKey || !samePrograms(held.program, request.Program) {
		return ownedApplicationImage{}, errors.Join(errors.New("message start: held image changed"), held.Close())
	}
	return held.ownedImage(), nil
}
