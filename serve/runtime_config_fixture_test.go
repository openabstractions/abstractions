package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

var runtimeConfigFixtureSerial atomic.Uint64

// serveRuntimeConfigFixture serves a config service over the user file at
// path on options' config endpoint, choosing a fresh endpoint when none is set.
func serveRuntimeConfigFixture(t *testing.T, options *runtimeFlags, path string) *configservice.Host {
	t.Helper()
	if options.configEndpoint == "" {
		options.configEndpoint = listen.Endpoint(fmt.Sprintf("config-fixture-%d-%d", os.Getpid(), runtimeConfigFixtureSerial.Add(1)))
	}
	h, err := configservice.ListenWithStore(options.configEndpoint, casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, path)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		t.Skip("Darwin Unix refused Program proof; this native Config fixture needs a Program-capable endpoint")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = h.OmitMachineRung(); err != nil {
		h.Close()
		t.Fatal(err)
	}
	if err = h.EnableTypedConfig(configservice.TypedOptions{ReadPolicy: func(context.Context, *identity.Peer, string) error { return nil }}); err != nil {
		h.Close()
		t.Fatal(err)
	}
	if err = h.EnableObservation(configservice.FileObservation(path)); err != nil {
		h.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background()) }()
	t.Cleanup(func() {
		h.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("config service did not drain")
		}
	})
	return h
}
