package main

import (
	"context"
	"path/filepath"
	"testing"
)

// The runtime's packing is ready while the start's damage pass is still
// running: the pass runs behind the start.
func TestPackingStartIsReadyWhileTheDamagePassIsHeld(t *testing.T) {
	state := t.TempDir()
	hold, entered := make(chan struct{}), make(chan struct{}, 1)
	released := false
	release := func() {
		if !released {
			released = true
			close(hold)
		}
	}
	t.Cleanup(release)
	d := &modelDamage{told: filepath.Join(state, "model-damage"), logf: t.Logf, beforePass: func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-hold
	}}
	p := newRuntimePacking(t.Logf)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan func(), 1)
	go func() { returned <- p.serve(ctx, packingSetup{state: state, damage: d}) }()
	var wait func()
	select {
	case wait = <-returned:
	case <-waitLimit(t).Done():
		release()
		t.Fatal("the packing start waited for the damage pass")
	}
	select {
	case <-entered:
	case <-waitLimit(t).Done():
		release()
		t.Fatal("the start's damage pass never began")
	}
	release()
	cancel()
	wait()
}
