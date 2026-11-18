package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func holdActivationImage(ctx context.Context, image applicationAgentImage) (activationImageHold, error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, image.Program)
	if err != nil {
		return nil, err
	}
	if held.Key != image.Key {
		return nil, errors.Join(errors.New("activation: native image replaced"), held.Close())
	}
	return held, nil
}
