package main

import (
	"sync"
	"testing"
)

// One engine add reads the pairing state once and renews the router hosts
// once, counted from before the add to the end of its act. The engine's
// supervisor starts inside the add; its own readings after the act are its
// work, counted elsewhere.
func TestOneEngineAddReadsThePairingOnceAndRefreshesHostsOnce(t *testing.T) {
	rig := newAddPairingRig(t)
	name, endpointName := rig.names()
	providers := rig.pairing.services.providers
	if _, err := providers.awaitProjection(t.Context()); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var reads, refreshes int64
	before := func() (int64, int64) { return rig.pairing.state.reads.Load(), providers.hostRefreshes.Load() }
	startReads, startRefreshes := before()
	seen := func() { once.Do(func() { reads, refreshes = before() }) }
	editActEnded.Store(&seen)
	t.Cleanup(func() { editActEnded.Store(nil) })
	if out, err := rig.add(t, name, endpointName); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	ended := false
	once.Do(func() { ended = true })
	if ended {
		t.Fatal("the add ended no act")
	}
	if got := reads - startReads; got != 1 {
		t.Errorf("one add read the pairing state %d times", got)
	}
	if got := refreshes - startRefreshes; got != 1 {
		t.Errorf("one add renewed the router hosts %d times", got)
	}
	rig.listen(t, endpointName)
	rig.awaitReady(t, name)
}
