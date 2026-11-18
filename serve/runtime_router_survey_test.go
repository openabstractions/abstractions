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

// The stock Ollama endpoints are exercised through the composed runtime.
func TestRuntimeRouterReadShowsPulledModelAndIdleReadsNothing(t *testing.T) {
	var mu sync.Mutex
	var tags atomic.Int32
	models := []string{"fixture-chat:1b"}
	started := time.Now()
	var listedAt []time.Duration
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		tags.Add(1)
		mu.Lock()
		defer mu.Unlock()
		listedAt = append(listedAt, time.Since(started))
		names := make([]string, len(models))
		for i, m := range models {
			names[i] = fmt.Sprintf(`{"name":%q}`, m)
		}
		fmt.Fprintf(w, `{"models":[%s]}`, strings.Join(names, ","))
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"models":[]}`)) })
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)

	// The reading bound is a small share of the test's own deadline, long
	// enough for a burst of reads to finish within it.
	deadline, ok := t.Deadline()
	if !ok {
		t.Skip("not run: the reading bound is sized from the test deadline")
	}
	every := min(time.Until(deadline)/600, productDeclarationAge/16)
	quietSpan := 3 * every // ROUTE-IDLE observes three complete reading bounds.
	options, _ := isolatedRuntime(t)
	options.routerReadingEvery = every
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": upstream.URL})
	t.Cleanup(func() { declarationEnv = saved })
	if err := os.MkdirAll(filepath.Join(options.stateDir, "inference"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"declared":true}`
	if err := os.WriteFile(filepath.Join(options.stateDir, "inference", inferenceHostsFile), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	rightsState, err := composeRights(options)
	closeRightsAtCleanup(t, rightsState)
	if err != nil {
		t.Fatal(err)
	}
	report := func(error) {}
	credentials, err := composeCredentials(options, rightsState, report)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		assertListenersReleased(t, options)
		t.Skip("the composed runtime requires Program proof; Unix startup refusal is checked separately")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.close()
	composed, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	defer composed.Close()
	if _, err := composed.providers.adoptHostsBeforeReady(t.Context(), func(err error) { t.Error(err) }); err != nil {
		t.Fatal(err)
	}

	request := router.Request{Placement: router.PlacementLocal, Reserve: 4096}
	offered := func(offers []router.Offer, name string) bool {
		return slices.ContainsFunc(offers, func(o router.Offer) bool { return slices.Contains(o.Names, name) })
	}
	read := func(name string) {
		t.Helper()
		offers, _, err := composed.router.OfferContext(t.Context(), request)
		if err != nil || !offered(offers, name) {
			t.Fatalf("%q not offered: %+v, %v", name, offers, err)
		}
	}
	// The product survey lists the same upstream once more to prove the
	// engine program behind it. Every counted span starts with a product
	// reading just made, and no survey falls inside it.
	counted := func() int32 {
		p := composed.providers
		p.productsMu.Lock()
		if p.productHas {
			p.productAt = time.Now()
		}
		p.productsMu.Unlock()
		return tags.Load()
	}
	read("fixture-chat:1b")
	before := counted()
	idleFrom := time.Since(started)
	add := func(name string) {
		mu.Lock()
		models = append(models, name)
		mu.Unlock()
	}
	add("pulled-chat:2b")
	time.Sleep(quietSpan)
	if tags.Load() != before {
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("idle listed upstream %d times; idle began %v after the test, bound %v, listings at %v", tags.Load()-before, idleFrom, every, listedAt)
	}
	count := func(before, want int32) {
		t.Helper()
		if got := tags.Load() - before; got != want {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("upstream listings = %d, want %d; every listing since the test began, with the bound %v: %v", got, want, every, listedAt)
		}
	}

	var readers sync.WaitGroup
	launch := make(chan struct{})
	for range 8 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			<-launch
			offers, _, err := composed.router.OfferContext(t.Context(), request)
			if err != nil || !offered(offers, "pulled-chat:2b") {
				t.Errorf("pulled model not offered: %+v, %v", offers, err)
			}
		}()
	}
	launched := time.Now()
	t.Logf("the burst starts %v after the test began", launched.Sub(started))
	close(launch)
	readers.Wait()
	// Readers of one burst share one reading while it is younger than the bound.
	if elapsed := time.Since(launched); elapsed < every {
		count(before, 1)
	} else {
		t.Logf("the burst took %v, past the %v bound; its sharing is not observable", elapsed, every)
	}
	before = counted()
	read("pulled-chat:2b")
	// This is the committed family spelling, not a request for a variant.
	decision, _, routeErr := composed.router.RouteContext(t.Context(), router.Request{Model: "pulled-chat-2b"})
	if routeErr != nil || decision == nil || decision.Verdict != router.WouldLoad {
		t.Fatalf("bare committed family: %+v, %v", decision, routeErr)
	}
	// The burst's reading dates from its start. Reads within the bound reuse
	// it. Each engine request proves its loopback peer anew, and on Linux a
	// survey's requests can outlast this test's short bound.
	if elapsed := time.Since(launched); elapsed < every {
		count(before, 0)
	} else {
		t.Logf("the burst and its reads took %v, past the %v bound; their reuse is not observable", elapsed, every)
	}

	first, err := composed.router.ObserveOffer(t.Context(), request, "", 0)
	if err != nil || first.Cursor == "" {
		t.Fatal(first, err)
	}
	before = counted()
	request.Fresh = true
	unchanged, err := composed.router.ObserveOffer(t.Context(), request, first.Cursor, quietSpan)
	if err != nil || unchanged.Cursor != first.Cursor {
		t.Fatal(unchanged, err)
	}
	count(before, 0)
	request.Fresh = false

	// Restore a recent listing. Both a hit discovered early and an absent
	// alias have to exercise one real read, regardless of the age bound.
	read("pulled-chat:2b")
	add("late-chat:3b")
	for _, fixture := range []struct{ model, verdict string }{
		{"late-chat:3b", router.WouldLoad},
		{"absent-chat:1b", router.NotOnDisk},
	} {
		before = counted()
		decision, _, err := composed.router.RouteContext(t.Context(), router.Request{Model: fixture.model})
		if err != nil || decision == nil || decision.Verdict != fixture.verdict {
			t.Fatalf("route %s: %+v, %v", fixture.model, decision, err)
		}
		count(before, 1)
	}
}

// The bound HTTP gateway invokes this callback after its own admission.
// Rights for the model-list host are required before Router demand starts.
func TestGatewayModelListDemandRequiresHostAdmissionAndCallerContext(t *testing.T) {
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `{"models":[{"name":"fixture-chat:1b"}]}`)
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"models":[]}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	o := &inferenceOperator{router: router.New(router.Ollama(upstream.URL))}
	if got := listNames(o.windowModelNames(t.Context(), func(string) bool { return false })); len(got) != 0 || reads.Load() != 0 {
		t.Fatal("denied model listing touched its source", got, reads.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	allow := func(string) bool { return true }
	if got := listNames(o.windowModelNames(ctx, allow)); len(got) != 0 || reads.Load() != 0 {
		t.Fatal("canceled model listing touched its source", got, reads.Load())
	}
	var decisions atomic.Int32
	countedAllow := func(string) bool { decisions.Add(1); return true }
	if got := listNames(o.windowModelNames(t.Context(), countedAllow)); !slices.Equal(got, []string{"fixture-chat:1b"}) || reads.Load() != 1 {
		t.Fatal("admitted model listing did not demand the source once", got, reads.Load())
	}
	if decisions.Load() != 1 {
		t.Fatalf("one listing decided its one host %d times", decisions.Load())
	}
}

// On a fresh installation the first store read declares the standing model
// host. The caller is decided for that host before the read, and the read
// lists its models.
func TestGatewayModelListOnAFreshInstallationListsTheStandingHostsModels(t *testing.T) {
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `{"models":[{"name":"smollm2-135m"}]}`)
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"models":[]}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	r := router.New()
	// The first store refresh, running when the list arrives, declares the
	// standing host.
	var declare sync.Once
	r.SetListGate(func(context.Context) error {
		declare.Do(func() {
			host := router.Ollama(upstream.URL)
			host.Name = modelHostName
			r.SetHosts(host)
		})
		return nil
	})
	o := &inferenceOperator{router: r}
	var asked []string
	if got := listNames(o.windowModelNames(t.Context(), func(host string) bool { asked = append(asked, host); return false })); len(got) != 0 || reads.Load() != 0 {
		t.Fatal("a caller refused the standing host touched the stores", got, reads.Load())
	}
	if !slices.Equal(asked, []string{modelHostName}) {
		t.Fatalf("decided hosts %v, want the standing host", asked)
	}
	if got := listNames(o.windowModelNames(t.Context(), func(string) bool { return true })); !slices.Equal(got, []string{"smollm2-135m"}) {
		t.Fatalf("a fresh installation lists %v, want the standing host's model", got)
	}
}
