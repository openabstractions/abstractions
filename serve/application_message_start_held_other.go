//go:build !windows && !linux && !(darwin && cgo)

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func openMessageStartHeld(context.Context, string) (*oasetup.HeldApplicationManifest, error) {
	return nil, errors.New("message start: native owned process unavailable")
}
