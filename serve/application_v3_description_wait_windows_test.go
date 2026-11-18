//go:build windows

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// A caller of an instance's description waits for a read in progress only
// as long as its own time allows: while the application has not answered
// the first caller's read, a second caller with 100 ms returns after its
// 100 ms. Once the application answers, both share the one read.
func TestDescriptionWaitEndsWithItsCaller(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	k, err := f.g.load(t.Context(), nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	reads := 0
	f.mu.Lock()
	f.answer = func(name string, _ json.RawMessage) []byte {
		if name == "app_describe" {
			reads++
			if reads == 1 {
				close(entered)
			}
			<-release
		}
		return nil
	}
	f.mu.Unlock()
	f.s.descriptionMu.Lock()
	f.s.description = nil
	f.s.descriptionMu.Unlock()
	allow := func(context.Context) error { return nil }
	ctx, stop := testWaitContext(t, t.Context())
	defer stop()
	first := make(chan error, 1)
	go func() {
		_, _, err := f.g.description(ctx, applicationV3Caller{}, k, f.s, allow)
		first <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the first read did not reach the application")
	}
	// The first read is held until release closes, so any short wait ends first.
	const secondCallerWait = 100 * time.Millisecond
	short, cancel := context.WithTimeout(ctx, secondCallerWait)
	defer cancel()
	began := time.Now()
	if _, _, err := f.g.description(short, applicationV3Caller{}, k, f.s, allow); err == nil {
		t.Fatal("the second caller got a description that was not read")
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("the second caller waited %v behind the first read", waited)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal("the first read:", err)
	}
	f.mu.Lock()
	n := reads
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("the application was asked %d times", n)
	}
}
