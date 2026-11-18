package main

import (
	"context"
	"errors"
	"fmt"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

var inferenceWakeEndpoints atomic.Int64

// A model call takes the wake lease through the resource service's delegated
// acquire as the app that called, under that app's own hold-awake rule. An
// app without the rule gets no lease; releasing the call ends the lease and
// the platform wake request.
func TestInferenceWakeTakesTheCallingAppsWakeLease(t *testing.T) {
	me, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := me.Account()
	if err != nil {
		t.Fatal(err)
	}
	app := inference.Subject{Account: account, Program: identity.CanonicalProgramPath(filepath.Join(t.TempDir(), "chat-app.exe"))}
	other := inference.Subject{Account: account, Program: identity.CanonicalProgramPath(filepath.Join(t.TempDir(), "other-app.exe"))}
	var mu sync.RWMutex
	permit := map[string]bool{app.Program: true}
	var taken, released atomic.Int32
	table := resourceservice.NewTable(nil, nil, 0)
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{Table: table,
		Standing: func(_ context.Context, who resourceservice.Subject, action, resource string) error {
			mu.RLock()
			defer mu.RUnlock()
			if who.Account != account || action != resourceservice.ActionHold || resource != resourceservice.ResourceAwake || !permit[who.Program] {
				return errors.New("not granted")
			}
			return nil
		},
		KeepSystemAwake: func(string) (func(), error) {
			taken.Add(1)
			return func() { released.Add(1) }, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("inference-wake-%d-%d", os.Getpid(), inferenceWakeEndpoints.Add(1)))
	if err := listen.CanEver(endpoint, resourceservice.Bound); err != nil {
		t.Skip(err)
	}
	host, err := resourceservice.Listen(endpoint, table)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.EnableLeases(book); err != nil {
		t.Fatal(err)
	}
	if err := host.EnableEnforcer(runtimeDownloadWakeEnforcer); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	defer func() {
		cancel()
		host.Close()
		<-done
	}()
	client := resclient.NewLeasesClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)})
	var reports []error
	hold := inferenceWake(client, func(err error) { reports = append(reports, err) })
	release, err := hold(ctx, app, "model call fixture-model on fixture-host")
	if err != nil {
		t.Fatal(err)
	}
	rows := book.AwakeHolds()
	if len(rows) != 1 || rows[0].Program != app.Program || rows[0].Account != account {
		t.Fatalf("the app's wake lease: %+v", rows)
	}
	if taken.Load() != 1 || released.Load() != 0 {
		t.Fatalf("platform wake taken=%d released=%d", taken.Load(), released.Load())
	}
	for range 2 {
		if release, err := hold(ctx, other, "model call fixture-model on fixture-host"); err != nil || release != nil {
			t.Fatalf("an app without the hold-awake rule: held=%v err=%v", release != nil, err)
		}
	}
	if len(reports) != 1 {
		t.Fatalf("the refusal was reported %d times: %v", len(reports), reports)
	}
	if rows := book.AwakeHolds(); len(rows) != 1 || rows[0].Program != app.Program {
		t.Fatalf("a refused app changed the wake leases: %+v", rows)
	}
	// The person stops the app's wake right while its call runs.
	mu.Lock()
	permit[app.Program] = false
	mu.Unlock()
	book.Recheck(context.Background())
	// The stopped right ends the lease, and that ends the platform request.
	for len(book.AwakeHolds()) != 0 {
		time.Sleep(time.Millisecond)
	}
	release()
	for released.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if released.Load() != 1 {
		t.Fatalf("the platform wake request stayed: taken=%d released=%d", taken.Load(), released.Load())
	}
}
