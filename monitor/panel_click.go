package main

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// panelLifetime ends when the Panel process shuts down. A click runs on it:
// closing the window leaves a running click to finish.
var panelLifetime, endPanelLifetime = context.WithCancel(context.Background())

// panelClicks counts the clicks still running: the window hides instead of
// closing while any runs, and the process waits for them.
var panelClicks clickCount

// clickCount counts running clicks.
type clickCount struct {
	mu   sync.Mutex
	n    int
	idle chan struct{}
}

// Add counts delta more running clicks; a negative delta counts ended ones.
func (c *clickCount) Add(delta int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == 0 && delta > 0 {
		c.idle = make(chan struct{})
	}
	c.n += delta
	if c.n == 0 && c.idle != nil {
		close(c.idle)
		c.idle = nil
	}
}

// Done counts one click ended.
func (c *clickCount) Done() { c.Add(-1) }

// running returns a channel that closes once no click runs, or nil when none
// runs now.
func (c *clickCount) running() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.idle == nil {
		return nil
	}
	return c.idle
}

// panelCall is the context of one Panel request. A read (GET or HEAD) ends
// with its request, as when the window closes. Any other method is a click:
// it carries the request's values, runs to its end after the window closed,
// and ends only with the Panel process.
func panelCall(r *http.Request) (context.Context, context.CancelFunc) {
	if r.Method == "" || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return context.WithCancel(r.Context())
	}
	return panelClick(r)
}

// panelStepBudget bounds a request that is one step against the runtime: a
// read and a write of one setting, key, host, credential or selection. It
// is the budget a notification click's runtime call has
// (panelNotificationClicks).
const panelStepBudget = 10 * time.Second

// panelStep bounds the request ctx, made by panelCall or panelRead, to one
// step of panelStepBudget; cancel is the request's own end. The generated
// clients fill no limit of their own: a runtime that took the step's call
// and never answers ends the request with an error, the window can close,
// and the person clicks again.
func panelStep(ctx context.Context, cancel context.CancelFunc) (context.Context, context.CancelFunc) {
	step, stop := context.WithTimeout(ctx, panelStepBudget)
	return step, func() {
		stop()
		cancel()
	}
}

// panelRead is the context of a request that only reads, polls or waits for
// the next change, whatever its method: it ends with its request.
func panelRead(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithCancel(r.Context())
}

// panelClick is the context of a click: r's values on the Panel process's
// lifetime. Its cancel marks the click ended.
func panelClick(r *http.Request) (context.Context, context.CancelFunc) {
	panelClicks.Add(1)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	stop := context.AfterFunc(panelLifetime, cancel)
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			stop()
			cancel()
			panelClicks.Done()
		})
	}
}

// waitPanelClicks returns once every running click ended, or when the Panel
// process's lifetime ends, which ends them.
func waitPanelClicks() {
	if done := panelClicks.running(); done != nil {
		holdPanelProcess(done)
	}
}

// panelJoin runs identical clicks once: a click whose method, address and
// body match one still running waits for that click's answer and shares it,
// while no other click on the same address started after it. A click with a
// different body in between, as Turn on between two Turn offs, makes the
// next one run on its own.
type panelJoin struct {
	mu      sync.Mutex
	running map[string]*panelJoined
	// latest is the key of the last click started on each address.
	latest map[string]string
	// joined, when set, hears each click that joins a running one.
	joined func()
}

type panelJoined struct {
	done chan struct{}
	out  panelResourceResponse
}

// do answers the click key with run's answer, starting run only when no
// identical click is running. A read is never joined. A joining request
// whose own ctx ends first is answered as aborted; one whose first request
// was aborted while it is still wanted runs on its own.
func (j *panelJoin) do(ctx context.Context, method, route, key string, run func() panelResourceResponse) panelResourceResponse {
	if method == "" || method == http.MethodGet || method == http.MethodHead {
		return run()
	}
	j.mu.Lock()
	if j.running == nil {
		j.running, j.latest = map[string]*panelJoined{}, map[string]string{}
	}
	if first, ok := j.running[key]; ok && j.latest[route] == key {
		heard := j.joined
		j.mu.Unlock()
		if heard != nil {
			heard()
		}
		select {
		case <-first.done:
			if first.out.Aborted && ctx.Err() == nil {
				// The first request ended with its page; this one is still
				// wanted and makes its own request.
				return j.do(ctx, method, route, key, run)
			}
			return first.out
		case <-ctx.Done():
			return panelResourceResponse{Aborted: true}
		}
	}
	joined := &panelJoined{done: make(chan struct{})}
	j.running[key] = joined
	j.latest[route] = key
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		if j.running[key] == joined {
			delete(j.running, key)
		}
		if j.latest[route] == key && j.running[key] == nil {
			delete(j.latest, route)
		}
		j.mu.Unlock()
		close(joined.done)
	}()
	joined.out = run()
	return joined.out
}
