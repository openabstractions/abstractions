//go:build !windows && !linux

package main

import (
	"context"
	"errors"
)

func openMessageStartHeld(context.Context, string) (*heldApplicationManifest, error) {
	return nil, errors.New("message start: native owned process unavailable")
}
