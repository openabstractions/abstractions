package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
)

// listNames is the names of a model list, its error aside.
func listNames(names []string, _ error) []string { return names }

// standInHost lists models and counts its listings. While hold is set, a
// listing waits until the channel it holds is closed.
type standInHost struct {
	server   *httptest.Server
	listings atomic.Int32
	mu       sync.Mutex
	hold     chan struct{}
	entered  chan struct{}
}

func newStandInHost(t *testing.T, models ...string) *standInHost {
	h := &standInHost{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		h.listings.Add(1)
		h.mu.Lock()
		hold, entered := h.hold, h.entered
		h.hold, h.entered = nil, nil
		h.mu.Unlock()
		if hold != nil {
			close(entered)
			<-hold
		}
		names := make([]string, len(models))
		for i, m := range models {
			names[i] = fmt.Sprintf(`{"name":%q}`, m)
		}
		fmt.Fprintf(w, `{"models":[%s]}`, strings.Join(names, ","))
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"models":[]}`)) })
	h.server = httptest.NewServer(mux)
	t.Cleanup(h.server.Close)
	return h
}

// holdNext makes the next listing wait; entered closes when it arrives.
func (h *standInHost) holdNext() (entered, release chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hold, h.entered = make(chan struct{}), make(chan struct{})
	return h.entered, h.hold
}

// startModelListRuntime composes the runtime with first as its Ollama
// server, adopts its hosts and serves it until the test ends. before runs
// on the declaration folder ahead of the start. damaged counts the reports
// of broken.json.
func startModelListRuntime(t *testing.T, first *standInHost, before func(dir string)) (*runtimeInference, *atomic.Int32) {
	t.Helper()
	composed, damaged := composeModelListRuntime(t, first, before)
	serveModelListRuntime(t, composed)
	return composed, damaged
}

// serveModelListRuntime serves composed until the test ends.
func serveModelListRuntime(t *testing.T, composed *runtimeInference) {
	serveCtx, stopServe := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- composed.Serve(serveCtx) }()
	t.Cleanup(func() { stopServe(); <-served })
}

// composeModelListRuntime is startModelListRuntime up to the point where
// the runtime serves.
func composeModelListRuntime(t *testing.T, first *standInHost, before func(dir string)) (*runtimeInference, *atomic.Int32) {
	t.Helper()
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": first.server.URL})
	t.Cleanup(func() { declarationEnv = saved })
	inference := filepath.Join(options.stateDir, "inference")
	if err := os.MkdirAll(inference, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inference, inferenceHostsFile), []byte(`{"declared":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rightsState, err := composeRights(options)
	closeRightsAtCleanup(t, rightsState)
	if err != nil {
		t.Fatal(err)
	}
	damaged := new(atomic.Int32)
	report := func(err error) {
		if strings.Contains(err.Error(), "damaged declaration broken.json") {
			damaged.Add(1)
		}
	}
	credentials, err := composeCredentials(options, rightsState, report)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		t.Skip("the composed runtime requires Program proof")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(credentials.close)
	composed, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { composed.Close() })
	if err := os.MkdirAll(composed.providers.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(composed.providers.dir)
	}
	if _, err := composed.providers.adoptHostsBeforeReady(t.Context(), func(err error) { t.Log(err) }); err != nil {
		t.Fatal(err)
	}
	return composed, damaged
}

// A model list asked for while the runtime is still starting waits for the
// first store reading of this start and lists the model. A list whose
// caller's time ends first is an error, never an empty list.
func TestAModelListAskedDuringStartWaitsForTheFirstReading(t *testing.T) {
	composed, _ := composeModelListRuntime(t, newStandInHost(t, "m"), nil)
	early, cancel := context.WithCancel(t.Context())
	cancel()
	if families, _, err := composed.router.ModelsContext(early, false); err == nil {
		t.Fatalf("a list whose caller ended before the first reading: %v, no error", families)
	}
	listed := make(chan error, 1)
	var finishedAtAnswer uint64
	var families []router.Family
	go func() {
		var err error
		families, _, err = composed.router.ModelsContext(t.Context(), false)
		composed.provenance.readsMu.Lock()
		finishedAtAnswer = composed.provenance.readsFinished
		composed.provenance.readsMu.Unlock()
		listed <- err
	}()
	serveModelListRuntime(t, composed)
	if err := <-listed; err != nil {
		t.Fatal(err)
	}
	if finishedAtAnswer == 0 {
		t.Fatal("the list answered before the first store reading of this start finished")
	}
	names := []string{}
	for _, f := range families {
		for _, a := range f.Names {
			names = append(names, a.Name)
		}
	}
	if !slices.Contains(names, "m") {
		t.Fatalf("listed %v", names)
	}
	// A runtime that stops before its store reading starts has no list to
	// give: the answer is an error.
	stopped, _ := composeModelListRuntime(t, newStandInHost(t, "m"), nil)
	stopped.provenance.stop()
	if families, _, err := stopped.router.ModelsContext(t.Context(), false); err == nil {
		t.Fatalf("a list from a runtime whose store reading never started: %v, no error", families)
	}
}

// Model lists share host readings: a list waits for a running reading, many
// lists cause none of their own within the reading bound, and a damaged
// declaration leaves only itself out.
func TestModelListsShareOneHostReading(t *testing.T) {
	first := newStandInHost(t, "fixture-chat:1b")
	composed, damaged := startModelListRuntime(t, first, nil)
	// A damaged declaration arrives after the start.
	if err := os.WriteFile(filepath.Join(composed.providers.dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The start reads the stores and every host once.
	if err := composed.operator.refreshHosts(t.Context()); err != nil {
		t.Log(err)
	}
	allow := func(string) bool { return true }
	list := func() []string {
		names, err := composed.operator.windowModelNames(t.Context(), allow)
		if err != nil {
			t.Error(err)
		}
		return names
	}
	measure := func(what string, n int, parallel bool) int32 {
		t.Helper()
		listings, reads, start := first.listings.Load(), hostDeclarationReads.Load(), time.Now()
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			call := func() {
				defer wg.Done()
				if got := list(); !slices.Contains(got, "fixture-chat:1b") {
					t.Errorf("%s listed %v", what, got)
				}
			}
			if parallel {
				go call()
			} else {
				call()
			}
		}
		wg.Wait()
		got := first.listings.Load() - listings
		t.Logf("%s: %d host listings, %d declaration folder reads, %v", what, got, hostDeclarationReads.Load()-reads, time.Since(start))
		return got
	}
	measure("first model list", 1, false)
	if damaged.Load() == 0 {
		t.Fatal("the damaged declaration was not reported")
	}
	if got := measure("ten model lists in a row", 10, false); got != 0 {
		t.Fatalf("ten lists within the reading bound read the host %d times", got)
	}
	listings, reads := first.listings.Load(), hostDeclarationReads.Load()
	if _, _, err := composed.router.RouteContext(t.Context(), router.Request{Model: "fixture-chat:1b"}); err != nil {
		t.Fatal(err)
	}
	t.Logf("one chat route: %d host listings, %d declaration folder reads", first.listings.Load()-listings, hostDeclarationReads.Load()-reads)

	// A reading is held at the host. Lists that arrive meanwhile wait for it.
	entered, release := first.holdNext()
	routed := make(chan error, 1)
	go func() {
		_, _, err := composed.router.RouteContext(t.Context(), router.Request{Model: "absent-chat:1b"})
		routed <- err
	}()
	<-entered
	listings = first.listings.Load()
	during := make(chan []string, 8)
	for range 8 {
		go func() { during <- list() }()
	}
	close(release)
	for range 8 {
		if got := <-during; !slices.Contains(got, "fixture-chat:1b") {
			t.Fatalf("a list during the held reading is partial: %v", got)
		}
	}
	if err := <-routed; err != nil {
		t.Fatal(err)
	}
	// A listing asks a running local server again; the eight
	// lists share those readings.
	n := first.listings.Load() - listings
	t.Logf("eight lists during a running reading: %d more host listings", n)
	if n >= 8 {
		t.Fatalf("eight lists during a running reading read the host %d more times", n)
	}

	// The host is withdrawn in its declaration file while a reading of it
	// is held. Lists that arrive meanwhile return the roster before or after
	// the edit, whole; the next list shows the edit.
	entered, release = first.holdNext()
	go func() {
		_, _, err := composed.router.RouteContext(t.Context(), router.Request{Model: "absent-chat:2b"})
		routed <- err
	}()
	<-entered
	if err := os.WriteFile(composed.providers.disabledPath, []byte(`["ollama"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	refreshed := make(chan error, 1)
	go func() { refreshed <- composed.operator.refreshHosts(t.Context()) }()
	for range 8 {
		go func() { during <- list() }()
	}
	close(release)
	for range 8 {
		if got := <-during; len(got) != 0 && !slices.Equal(got, []string{"fixture-chat:1b"}) {
			t.Fatalf("a list during the edit is neither before nor after it: %v", got)
		}
	}
	if err := <-routed; err != nil {
		t.Fatal(err)
	}
	if err := <-refreshed; err != nil {
		t.Fatal(err)
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("the list after withdrawing the host is %v", got)
	}
}

// A damaged declaration present at the start is left out and reported; the
// start finishes and a host edit applies.
func TestDamagedDeclarationAtStartLeavesHostEditsWorking(t *testing.T) {
	first := newStandInHost(t, "fixture-chat:1b")
	composed, damaged := startModelListRuntime(t, first, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if damaged.Load() == 0 {
		t.Fatal("the damaged declaration was not reported")
	}
	allow := func(string) bool { return true }
	if got := listNames(composed.operator.windowModelNames(t.Context(), allow)); !slices.Equal(got, []string{"fixture-chat:1b"}) {
		var hosts []string
		for _, h := range composed.router.Hosts() {
			hosts = append(hosts, fmt.Sprintf("%s servable=%t", h.Name, h.Servable()))
		}
		fam, _ := composed.router.CommittedModels()
		t.Fatalf("the list beside a damaged declaration is %v; hosts %v; families %d", got, hosts, len(fam))
	}
	if err := os.WriteFile(composed.providers.disabledPath, []byte(`["ollama"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := composed.operator.refreshHosts(t.Context()); err != nil {
		t.Fatalf("a host edit after a start with a damaged declaration: %v", err)
	}
	if got := listNames(composed.operator.windowModelNames(t.Context(), allow)); len(got) != 0 {
		t.Fatalf("the list after withdrawing the host is %v", got)
	}
}
