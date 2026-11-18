package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPermissionAdoptionMarkerLockFailureLeavesFreshAccountUnwritten(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state := options.stateDir
	marker := filepath.Join(state, "rights", defaultsMarkerFile)
	if err := os.MkdirAll(marker+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	reachedReady := false
	err := runRuntimeReady(ctx, options, func() error {
		reachedReady = true
		return errors.New("test stopped after the runtime became ready")
	})
	if !errors.Is(err, errInitialPermissionMarker) || reachedReady {
		t.Errorf("startup continued after the new account's marker lock could not open: %v", err)
	}
	for _, path := range []string{
		marker,
		filepath.Join(state, "rights", "decisions.json"),
		filepath.Join(nativeRegistrationPath(state), "index.json"),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("startup wrote %s before it could save the fresh marker: %v", filepath.Base(path), err)
		}
	}
}
