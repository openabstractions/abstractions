//go:build !windows && !linux && !darwin

package main

import (
	"context"
	"errors"
)

func launchApplication(context.Context, string, []string) error {
	return errors.New("application activation has no verified interactive session on this platform")
}
