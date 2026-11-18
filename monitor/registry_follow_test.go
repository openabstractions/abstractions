package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	router "github.com/openabstractions/abstraction-router/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// followedRegistry is a Registry whose Observe keeps registry@1's cursor
// rule: an empty or stale cursor answers at once, and the current cursor
// waits until a change or wait_ms.
type followedRegistry struct {
	fixedRegistry
	lock     sync.Mutex
	revision int
	changed  chan struct{}
	waits    int
	// waiting receives once per Observe that starts to wait.
	waiting chan struct{}
}

func (r *followedRegistry) current() (string, chan struct{}) {
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return fmt.Sprintf("providers-c%d", r.revision), r.changed
}

func (r *followedRegistry) Observe(cursor string, wait int64) (fwire.DeclarationObservation, error) {
	now, changed := r.current()
	if cursor != "" && cursor == now {
		r.lock.Lock()
		r.waits++
		r.lock.Unlock()
		r.waiting <- struct{}{}
		timer := time.NewTimer(time.Duration(wait) * time.Millisecond)
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		now, _ = r.current()
	}
	return fwire.DeclarationObservation{Outcome: fwire.DeclarationListOutcomePage, Cursor: now, Declarations: []fwire.DeclarationState{}}, nil
}

func (r *followedRegistry) change() {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.revision++
	if r.changed != nil {
		close(r.changed)
	}
	r.changed = make(chan struct{})
}

// /registry/view follows the Registry's own Observe through the runtime:
// the reading carries the cursors of the page's waits, a request with them
// waits until the declarations change and then answers the new reading with
// one Observe wait, and an ended wait answers unchanged with the same cursor.
// This runtime serves no inference operator and no router: the reading still
// encodes, with those parts unavailable beside their errors, and their waits
// are left out of the follow.
func TestRegistryViewFollowsRegistryObserve(t *testing.T) {
	own(t)
	registry := &followedRegistry{waiting: make(chan struct{}, 4)}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		at := sideEndpoint(t, o, "registry-v1", "-registry")
		l, err := listen.Listen(at)
		if err != nil {
			t.Fatal(err)
		}
		o.Registry, o.RegistryEndpoint = registryService{listener: l, handler: registry}, at
	})
	h := newTestPanel(t).handler("test-key")
	first := decodePanel[registryView](t, 200, panelRequest(t, h, "/registry/view", nil).Body.Bytes())
	if cursors := decodeActivityToken(first.Cursor); cursors["registry"] != "providers-c0" || !strings.HasPrefix(cursors["hosts"], activityOff) || !strings.HasPrefix(cursors["operator"], activityOff) || first.Unchanged || first.ProviderError != "" || len(first.Providers.Declarations) != 3 ||
		first.HostsError == "" || first.Hosts.Outcome.String() != "unavailable" {
		t.Fatalf("arrival reading %+v", first)
	}
	wait := int64(30000)
	if deadline, ok := t.Deadline(); ok {
		wait = min(wait, time.Until(deadline).Milliseconds()/2)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() {
		answered <- panelRequest(t, h, fmt.Sprintf("/registry/view?cursor=%s&wait_ms=%d", first.Cursor, wait), nil)
	}()
	select {
	case <-registry.waiting:
	case <-t.Context().Done():
		t.Fatal("the follow request never waited on the Registry")
	}
	registry.change()
	response := <-answered
	if elapsed := time.Since(started); elapsed.Milliseconds() >= wait {
		t.Fatalf("the change arrived at the wait's end (%v), not on the event", elapsed)
	}
	next := decodePanel[registryView](t, response.Code, response.Body.Bytes())
	if next.Unchanged || decodeActivityToken(next.Cursor)["registry"] != "providers-c1" || len(next.Providers.Declarations) != 3 {
		t.Fatalf("followed reading %+v", next)
	}
	if registry.waits != 1 {
		t.Fatalf("one change took %d Observe waits", registry.waits)
	}
	ended := decodePanel[registryView](t, 200, panelRequest(t, h, "/registry/view?cursor="+next.Cursor+"&wait_ms=1", nil).Body.Bytes())
	if !ended.Unchanged || ended.Cursor != next.Cursor {
		t.Fatalf("an ended wait %+v", ended)
	}
	for _, query := range []string{"?wait_ms=10", "?cursor=c&wait_ms=30001", "?cursor=c&wait_ms=x"} {
		if r := panelRequest(t, h, "/registry/view"+query, nil); r.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", query, r.Code)
		}
	}
}

// observedOperator is panelOperator with ObserveOperator (INF-P6): its stamp
// holds the keys and a request count, and each change advances its gate.
type observedOperator struct {
	*panelOperator
	gate     *watch.Gate
	requests atomic.Int64
}

func (o *observedOperator) OperatorReads(context.Context, inference.Subject) (inferenceservice.OperatorReads, error) {
	return inferenceservice.OperatorReads{Hosts: true, Keys: true, Requests: true}, nil
}

func (o *observedOperator) OperatorStamp(context.Context, inferenceservice.OperatorReads) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return json.Marshal([]any{o.keys, o.requests.Load()})
}

func (o *observedOperator) OperatorChanges() *watch.Gate { return o.gate }

// A model call's request record wakes ObserveOperator, and the Registry page
// stays as it was: /registry/view answers unchanged at the wait's end. A key
// change answers a fresh reading on its event.
func TestRegistryViewIgnoresRequestRecords(t *testing.T) {
	own(t)
	operator := &observedOperator{panelOperator: &panelOperator{}, gate: watch.NewGate(watch.DefaultWaiters)}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		provider, err := inference.New(inference.Config{Router: router.New(),
			Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "not_granted", nil },
			Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
				return nil, "unknown"
			}})
		if err != nil {
			t.Fatal(err)
		}
		endpoint := sideEndpoint(t, o, "inference-v1", "-inference")
		h, err := inferenceservice.Listen(endpoint, provider)
		if err != nil {
			t.Fatal(err)
		}
		h.Operator = operator
		o.Inference, o.InferenceEndpoint = panelInference{Host: h, provider: provider}, endpoint
	})
	h := newTestPanel(t).handler("test-key")
	first := decodePanel[registryView](t, 200, panelRequest(t, h, "/registry/view", nil).Body.Bytes())
	if c := decodeActivityToken(first.Cursor)["operator"]; c == "" || strings.HasPrefix(c, activityOff) {
		t.Fatalf("operator wait %q", c)
	}
	follow := func(wait int64, during func()) (registryView, time.Duration) {
		answered := make(chan *httptest.ResponseRecorder, 1)
		started := time.Now()
		go func() {
			answered <- panelRequest(t, h, fmt.Sprintf("/registry/view?cursor=%s&wait_ms=%d", first.Cursor, wait), nil)
		}()
		time.Sleep(300 * time.Millisecond)
		during()
		r := <-answered
		return decodePanel[registryView](t, r.Code, r.Body.Bytes()), time.Since(started)
	}
	quiet, _ := follow(1500, func() { operator.requests.Add(1); operator.gate.Advance() })
	if !quiet.Unchanged {
		t.Fatalf("a request record refreshed the Registry page: %+v", quiet)
	}
	first.Cursor = quiet.Cursor
	changed, elapsed := follow(20000, func() {
		operator.IssueKey(context.Background(), inference.Subject{Program: "p"}, `C:\app.exe`, "openrouter")
		operator.gate.Advance()
	})
	if changed.Unchanged || elapsed > 10*time.Second {
		t.Fatalf("a key change answered %+v after %v", changed, elapsed)
	}
}
