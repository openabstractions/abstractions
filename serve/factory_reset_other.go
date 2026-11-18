//go:build !windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"path/filepath"
)

func factoryResetOffline(io.Writer) error { return errors.New("factory-reset: Windows required") }
func runtimeSettingsGuard(ctx context.Context, options runtimeFlags) (func(), error) {
	return runtimeStateGuardWithDefaults(ctx, options, func() (oasetup.ResetRoots, error) { return oasetup.ResetRoots{}, nil }, func(context.Context, oasetup.ResetRoots, bool) (func(), error) { return func() {}, nil }, func() ([]string, error) {
		state, err := defaultRuntimeStateDir()
		if err != nil {
			return nil, err
		}
		log, err := runtimeLogPath("")
		if err != nil {
			return nil, err
		}
		return []string{state, filepath.Dir(log)}, nil
	})
}

func settingsAccountRoots() (oasetup.ResetRoots, error) { return oasetup.ResetRoots{}, nil }

func factoryResetProfileGuard(context.Context, oasetup.ResetRoots) (func(), error) {
	return func() {}, nil
}
func factoryResetSecretPlan() ([]string, error)     { return nil, errors.New("Windows required") }
func factoryResetSecrets([]string, io.Writer) error { return errors.New("Windows required") }
