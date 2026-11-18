package main

import (
	"context"
	"sync"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// doneAsked tells the test when the call under test first takes its
// context's end, which it does only when it starts to wait.
type doneAsked struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (c *doneAsked) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

// A picture set just hosted on an idle on-demand provider is in its
// projected declaration before the router carries the host built from it.
// A call refused for no host in that moment waits within its caller's time
// for the router to carry the host, and is selected again; a call made once
// the router carries it does not wait.
func TestARouteWaitsForAProjectedHostTheRouterDoesNotCarryYet(t *testing.T) {
	routes := router.New()
	bindings := &runtimeHostBindings{router: routes}
	bindings.current.Store(&hostBindingPublication{view: hostBindingView{}})
	p := &runtimeProviders{hostBindings: bindings, supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	host := func(generation string) *providerSupervisor {
		s := &providerSupervisor{p: p, stop: make(chan struct{}), readiness: wire.DeclarationReadinessIdle, endpoint: "modelhost-media-" + generation,
			file: providerFile{Generation: generation, Declaration: providerDeclaration{Name: modelHostName, Program: testProgram(t),
				Contracts: []string{inference.ImageContract}, Resources: []string{"profile:image"}, Models: []string{"image:picture-set"},
				Activation: wire.ActivationOnDemand.String()}}}
		p.supervisors[modelHostName] = s
		return s
	}
	host("first")

	// The caller's time ends while the call waits.
	ending, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := &doneAsked{Context: ending, asked: make(chan struct{})}
	go func() {
		<-ended.asked
		cancel()
	}()
	if waited, err := p.awaitProjection(ended); !waited || err == nil {
		t.Fatalf("a host the router does not carry yet at the end of the caller's time: waited %v, %v", waited, err)
	}

	routes.SetHosts(p.nativeInferenceHostsObserved(t.Context(), nil)...)
	if waited, err := p.awaitProjection(t.Context()); waited || err != nil {
		t.Fatalf("the router carries the host and the call waited: waited %v, %v", waited, err)
	}

	// The set's hosting edits the declaration: the projection replaces the
	// supervisor, and the router still carries the host of the old binding.
	next := host("second")
	call := &doneAsked{Context: t.Context(), asked: make(chan struct{})}
	type result struct {
		waited bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		waited, err := p.awaitProjection(call)
		done <- result{waited, err}
	}()
	select {
	case <-call.asked:
	case got := <-done:
		t.Fatalf("the call did not wait for the replaced host: waited %v, %v", got.waited, got.err)
	}
	routes.SetHosts(p.nativeInferenceHostsObserved(t.Context(), nil)...)
	got := <-done
	if !got.waited || got.err != nil {
		t.Fatalf("the router's new host did not end the wait: waited %v, %v", got.waited, got.err)
	}
	carried := ""
	for _, h := range routes.Hosts() {
		if h.Name == modelHostName {
			carried = h.BindingID
		}
	}
	if carried != next.file.bindingID() {
		t.Fatalf("the router carries %q, want the projected binding %q", carried, next.file.bindingID())
	}
}
