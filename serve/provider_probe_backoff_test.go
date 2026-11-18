package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// An attached provider that is down is probed with a doubling wait capped at
// probeReady, is read ready within one probeReady of coming up, and after a
// ready reading is probed at probeWaiting again when it goes down. The real
// supervisor runs from a declaration file through runtimeProviders.Serve and
// probes an endpoint served by this process: down closes each connection
// unanswered, up answers Describe through the generated chat dispatcher.
func TestAnAttachedProviderThatIsDownIsProbedWithBackoff(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	newInstallationDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))

	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, providersDir), 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "backoff"
	f := providerFile{Version: providerFileVersion, DeclaredBy: "test", DeclaredAt: time.Now().UnixMilli(),
		Declaration: providerDeclaration{Name: name, Program: self, Arguments: []string{}, Endpoint: name, Transport: transportNative,
			Contracts: []string{inference.Contract}, Activation: "attach"}}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, providersDir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := openFixtureProviders(t, state, false, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	const waiting, ready = 20 * time.Millisecond, 320 * time.Millisecond
	// Each wait between probes is handed to the test, which ends it.
	type pause struct {
		d    time.Duration
		done chan time.Time
	}
	pauses := make(chan pause)
	p.timing = providerTiming{probeWaiting: waiting, probeReady: ready, backoffFirst: time.Hour, backoffMax: time.Hour,
		stable: time.Hour, probeBudget: 2 * time.Second, inventoryBudget: 2 * time.Second,
		after: func(d time.Duration) <-chan time.Time {
			done := make(chan time.Time, 1)
			pauses <- pause{d, done}
			return done
		}}
	s := p.lookup(name)
	if s == nil || s.endpointErr != nil {
		t.Fatalf("supervisor %v", s)
	}

	l, err := listen.Listen(s.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var up atomic.Bool
	var mu sync.Mutex
	var probes []time.Time // connections the provider closed unanswered
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			if !up.Load() {
				mu.Lock()
				probes = append(probes, time.Now())
				mu.Unlock()
				conn.Close()
				continue
			}
			go func() {
				defer conn.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
				if call != nil {
					defer call.Close()
				}
				if err != nil {
					return
				}
				reply, err := (&iwire.ChatDispatcher{Handler: fixtureChat{calls: filepath.Join(state, "calls")}}).ExchangeFrame(call.Frame)
				if err == nil {
					call.Reply(reply)
				}
			}()
		}
	}()
	downSince := func(since time.Time) []time.Time {
		mu.Lock()
		defer mu.Unlock()
		var out []time.Time
		for _, at := range probes {
			if !at.Before(since) {
				out = append(out, at)
			}
		}
		return out
	}

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- p.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		// Waits started while the supervisor stops end at once until Serve returns.
		stopped := make(chan struct{})
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			for {
				select {
				case p := <-pauses:
					p.done <- time.Time{}
				case <-stopped:
					return
				}
			}
		}()
		err := <-served
		close(stopped)
		<-drained
		if err != nil {
			t.Error(err)
		}
	})
	next := func(want time.Duration, phase string) pause {
		t.Helper()
		select {
		case got := <-pauses:
			if got.d != want {
				t.Fatalf("%s: wait %v, want %v", phase, got.d, want)
			}
			return got
		case <-testWait(t):
			t.Fatalf("%s: no wait for %v before the test deadline", phase, want)
		}
		return pause{}
	}

	// Down: the wait doubles from probeWaiting and stays at probeReady.
	for _, want := range []time.Duration{waiting, 2 * waiting, 4 * waiting, 8 * waiting, ready, ready} {
		next(want, "down").done <- time.Time{}
	}
	pending := next(ready, "down")
	if len(downSince(time.Time{})) < 7 {
		t.Fatalf("down provider was probed %d times, want one probe per wait", len(downSince(time.Time{})))
	}
	if s.ready() {
		t.Fatalf("read ready while down: %+v", s.state())
	}

	// Up: the next probe reads ready and the wait becomes probeReady.
	up.Store(true)
	pending.done <- time.Time{}
	held := next(ready, "up")
	if !s.ready() {
		t.Fatalf("not ready after coming up: %+v", s.state())
	}

	// Down again: the ready reading reset the wait to probeWaiting.
	up.Store(false)
	held.done <- time.Time{}
	next(waiting, "down again").done <- time.Time{}
	next(2*waiting, "down again").done <- time.Time{}
}
