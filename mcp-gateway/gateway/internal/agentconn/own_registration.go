package agentconn

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
)

// heldRegistration is this process's own registration while the runtime
// holds it for the person's answer to the app's name.
type heldRegistration struct {
	done       chan struct{}
	registered atomic.Bool
}

var ownRegistration struct {
	mu   sync.Mutex
	held *heldRegistration
}

// OwnRegistrationPending records that this process's registration is under
// way, as while it waits for the person's answer to its name. The returned
// done reports the outcome once: registered is true once the program is
// registered. Until then, an agent presence whose inbox the runtime confirms
// forbidden waits for done in place of a final verdict, and re-admits once
// if the program registered.
func OwnRegistrationPending() (done func(registered bool)) {
	h := &heldRegistration{done: make(chan struct{})}
	ownRegistration.mu.Lock()
	ownRegistration.held = h
	ownRegistration.mu.Unlock()
	var once sync.Once
	return func(registered bool) {
		once.Do(func() {
			h.registered.Store(registered)
			ownRegistration.mu.Lock()
			if ownRegistration.held == h {
				ownRegistration.held = nil
			}
			ownRegistration.mu.Unlock()
			close(h.done)
		})
	}
}

// ownRegistrationSnapshot is the registration under way now, or nil.
func ownRegistrationSnapshot() *heldRegistration {
	ownRegistration.mu.Lock()
	defer ownRegistration.mu.Unlock()
	return ownRegistration.held
}

// await reports whether h completed as registered, waiting for it. A nil h
// reports false at once, and so does the end of ctx.
func (h *heldRegistration) await(ctx context.Context) bool {
	if h == nil {
		return false
	}
	select {
	case <-h.done:
		return h.registered.Load()
	default:
		log.Printf("agent presence: waits for this program's registration")
	}
	select {
	case <-h.done:
		return h.registered.Load()
	case <-ctx.Done():
		return false
	}
}
