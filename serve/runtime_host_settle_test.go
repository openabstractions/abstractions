package main

import (
	"context"
	"runtime"
	"testing"
)

// A model list that meets a host edit answers when the edit ends, also when
// the edit's reread publishes no new view: the held view serves.
func TestModelListWaitEndsWithTheEditThatPublishedNothing(t *testing.T) {
	b := &runtimeHostBindings{}
	b.current.Store(&hostBindingPublication{view: hostBindingView{}, held: true})
	if b.fence(1) == nil {
		t.Fatal("the edit was refused")
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	done := make(chan error, 1)
	go func() { done <- b.awaitSettled(ctx) }()
	// The list has taken its wake channel once one exists.
	for {
		b.stateMu.Lock()
		waiting := b.state != nil
		b.stateMu.Unlock()
		if waiting {
			break
		}
		runtime.Gosched()
	}
	b.fence(-1)
	if err := <-done; err != nil {
		t.Fatal("the list waited past the edit's end:", err)
	}
}

// With no view published and nothing running, the list starts the refresh
// itself; a refresh that ends without a view gives the plain reason at once.
func TestModelListStartsTheRefreshNobodyRuns(t *testing.T) {
	b := &runtimeHostBindings{recovery: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refreshed := make(chan struct{}, 1)
	go b.recover(ctx, func(context.Context) {
		select {
		case refreshed <- struct{}{}:
		default:
		}
	})
	listCtx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		listCtx, stop = context.WithDeadline(listCtx, deadline)
		defer stop()
	}
	err := b.awaitSettled(listCtx)
	if err == nil || listCtx.Err() != nil {
		t.Fatalf("the list answered %v after its deadline %v", err, listCtx.Err())
	}
	select {
	case <-refreshed:
	default:
		t.Fatal("the list did not start the refresh")
	}
}
