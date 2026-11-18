package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// A fresh account whose marker lock is held longer than one decision read
// still adopts on the start's own deadline and starts with rights.
// markerHeld holds the marker's lock across many of CAS's 10 ms lock
// retries, so a first save that refuses at once instead of waiting fails.
const markerHeld = 900 * time.Millisecond

func TestFreshAdoptionWaitsOnStartDeadline(t *testing.T) {
	options, _ := isolatedRuntime(t)
	options.stateDir = t.TempDir()
	marker := filepath.Join(options.stateDir, "rights", defaultsMarkerFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	locked, release := make(chan struct{}), make(chan struct{})
	held := errors.New("held")
	go cas.ChangeLimit(marker, maxDefaultsMarker, func([]byte) ([]byte, error) {
		close(locked)
		<-release
		return nil, held
	})
	<-locked
	time.AfterFunc(markerHeld, func() { close(release) })
	r, err := composeRightsBeforeLoad(t.Context(), options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	if r.policyOutage || r.automaticReceipts.adoptionPending.Load() {
		t.Fatalf("outage=%v pending=%v", r.policyOutage, r.automaticReceipts.adoptionPending.Load())
	}
}
