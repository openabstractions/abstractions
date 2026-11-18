//go:build !windows && !linux && (!darwin || !cgo)

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func startOwnedApplication(_ context.Context, image oasetup.OwnedApplicationImage, _ ownedApplicationBinding, _ []string, _ func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error) {
	if image.Close != nil {
		_ = image.Close()
	}
	return nil, errors.New("application host: native owned launch is unsupported on this platform")
}
