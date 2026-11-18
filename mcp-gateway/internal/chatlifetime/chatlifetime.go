// Package chatlifetime keeps accepted chat operations with the MCP connection
// that started them, including operations returned to the caller as working.
package chatlifetime

import (
	"context"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

const (
	maxHeld      = 8
	cancelBudget = time.Second
)

type sessionKey struct{}
type heldKey struct{}

type session struct {
	mu      sync.Mutex
	held    map[*Held]struct{}
	closing bool
	starts  sync.WaitGroup
}

type port interface {
	Observe(context.Context, string, int64, int64, int64, int64) (wire.ChatPage, error)
	Cancel(context.Context, string) (wire.ChatCancellation, error)
}

// Held reserves one session slot before Start and binds the exact accepted
// handle and native client before any later caller-side save.
type Held struct {
	session   *session
	startOnce sync.Once
	mu        sync.Mutex
	client    port
	id        string
	ended     bool
	canceling chan struct{}
}

// Run joins the typed cleanup before the MCP server's command can exit.
func Run(ctx context.Context, run func(context.Context) error) error {
	s := &session{held: make(map[*Held]struct{})}
	serving, end := context.WithCancel(ctx)
	defer func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		end()
		s.starts.Wait()
		var group sync.WaitGroup
		for _, held := range s.snapshot() {
			group.Go(func() { held.Cancel(ctx) })
		}
		group.Wait()
	}()
	return run(context.WithValue(serving, sessionKey{}, s))
}

func (s *session) snapshot() []*Held {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := make([]*Held, 0, len(s.held))
	for h := range s.held {
		held = append(held, h)
	}
	return held
}

func (s *session) reserve() *Held {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || len(s.held) >= maxHeld {
		return nil
	}
	h := &Held{session: s}
	s.held[h] = struct{}{}
	s.starts.Add(1)
	return h
}

// Reserve bounds custody of accepted operations while disconnected follow
// calls can still resume. Only a caller's own Observe or Cancel retires a
// held operation before session shutdown.
func Reserve(ctx context.Context) *Held {
	s, _ := ctx.Value(sessionKey{}).(*session)
	if s == nil {
		return &Held{}
	}
	return s.reserve()
}

// Accept binds the original native admission. The context carries it for the
// initial follow even in a caller which lacks an MCP session owner.
func (h *Held) Accept(ctx context.Context, client port, id string) context.Context {
	h.mu.Lock()
	h.client, h.id = client, id
	h.mu.Unlock()
	h.settleStart()
	return context.WithValue(ctx, heldKey{}, h)
}

func (h *Held) matches(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.ended && h.client != nil && h.id == id
}

// Lookup returns only this connection's own accepted operation.
func Lookup(ctx context.Context, id string) *Held {
	if h, _ := ctx.Value(heldKey{}).(*Held); h != nil && h.matches(id) {
		return h
	}
	s, _ := ctx.Value(sessionKey{}).(*session)
	if s == nil {
		return nil
	}
	var found *Held
	for _, h := range s.snapshot() {
		if h.matches(id) {
			if found != nil {
				return nil
			}
			found = h
		}
	}
	return found
}

// Observe uses the client originally bound to this accepted handle.
func (h *Held) Observe(ctx context.Context, _ string, cursor, events, bytes, waitMS int64) (wire.ChatPage, error) {
	h.mu.Lock()
	client, id := h.client, h.id
	h.mu.Unlock()
	return client.Observe(ctx, id, cursor, events, bytes, waitMS)
}

// Finish releases a preaccept slot or a verified terminal operation.
func (h *Held) Finish() {
	h.mu.Lock()
	h.ended = true
	idle := h.canceling == nil
	h.mu.Unlock()
	if idle {
		h.remove()
	}
	h.settleStart()
}

func (h *Held) settleStart() {
	if h.session != nil {
		h.startOnce.Do(h.session.starts.Done)
	}
}

func (h *Held) remove() {
	if h.session != nil {
		h.session.mu.Lock()
		delete(h.session.held, h)
		h.session.mu.Unlock()
	}
}

// Cancel uses a fresh bounded exchange on the same native client. If the
// result is unclear, the slot stays held for the connection's final cleanup.
func (h *Held) Cancel(ctx context.Context) {
	h.mu.Lock()
	if other := h.canceling; other != nil {
		h.mu.Unlock()
		<-other
		return
	}
	if h.ended || h.client == nil {
		h.mu.Unlock()
		return
	}
	done := make(chan struct{})
	h.canceling = done
	client, id := h.client, h.id
	h.mu.Unlock()
	var settled bool
	defer func() {
		h.mu.Lock()
		h.ended = h.ended || settled
		ended := h.ended
		h.canceling = nil
		close(done)
		h.mu.Unlock()
		if ended {
			h.remove()
		}
	}()
	call, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelBudget)
	defer stop()
	result, err := client.Cancel(call, id)
	settled = err == nil && (result.Outcome == wire.CancelOutcomeCancelled || result.Outcome == wire.CancelOutcomeEnded || result.Outcome == wire.CancelOutcomeUnknown)
}
