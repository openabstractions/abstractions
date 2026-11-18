package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// inferenceRightsRecovery owns a broadcast for actual policy commits and
// checked file recovery. Host binding publication has its own owner.
type inferenceRightsRecovery struct {
	rights               *runtimeRights
	bindings             *runtimeHostBindings
	stopped              <-chan struct{}
	mu                   sync.Mutex
	changed              chan struct{}
	inventoryEpoch       chan struct{}
	fileWatchUnavailable bool
}

func startInferenceRightsRecovery(rights *runtimeRights, bindings *runtimeHostBindings) (*inferenceRightsRecovery, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &inferenceRightsRecovery{rights: rights, bindings: bindings, stopped: ctx.Done(),
		changed: make(chan struct{}), inventoryEpoch: make(chan struct{})}
	if rights == nil || rights.policy == nil || rights.policyOutage {
		// A startup policy outage is sealed until another runtime starts.
		return r, cancel
	}
	remove := rights.policy.OnChange(r.signal)
	if rights.path == "" {
		return r, func() { cancel(); remove() }
	}
	events, stopWatch, _, err := watch.Dirs([]string{filepath.Dir(rights.path)}, []string{rights.path})
	if err != nil {
		r.fileWatchUnavailable = true
		return r, func() { cancel(); remove() }
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopWatch()
		for {
			select {
			case <-ctx.Done():
				return
			case _, open := <-events:
				if !open {
					r.mu.Lock()
					r.fileWatchUnavailable = true
					r.signalLocked()
					r.mu.Unlock()
					return
				}
				// Invalidate the path view immediately. Wake its worker
				// after the checked read so it also sees recovery from
				// a transient failure at the start of this notice.
				if ctx.Err() == nil {
					r.mu.Lock()
					r.invalidateInventoryLocked()
					r.mu.Unlock()
					readable := rights.checkState(ctx) == nil
					r.signal()
					if readable {
						bindings.requestRightsRecovery()
						if bindings != nil {
							bindings.signalRules()
						}
					}
				}
			}
		}
	}()
	return r, func() { cancel(); remove(); <-done }
}

func (r *inferenceRightsRecovery) signal() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.signalLocked()
}

func (r *inferenceRightsRecovery) signalLocked() {
	select {
	case <-r.stopped:
	default:
		r.invalidateInventoryLocked()
		r.inventoryEpoch = make(chan struct{})
		close(r.changed)
		r.changed = make(chan struct{})
	}
}

func (r *inferenceRightsRecovery) invalidateInventoryLocked() {
	select {
	case <-r.inventoryEpoch:
	default:
		close(r.inventoryEpoch)
	}
}

// inferenceRightsWait captures the exact event generations before the read
// they can overtake. Its error has no policy text, path, or subject data.
type inferenceRightsWait struct {
	owner           *inferenceRightsRecovery
	policy, binding <-chan struct{}
}

func (r *inferenceRightsRecovery) policyWatch() (epoch, changed <-chan struct{}, unavailable bool) {
	if r == nil {
		return nil, nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inventoryEpoch, r.changed, r.fileWatchUnavailable
}

// A held registry can confirm a serving binding, never an absence.
// Subscribe before reading so publication cannot pass an arriving caller.
func (r *inferenceRightsRecovery) awaitHostPublication(ctx context.Context) (bool, error) {
	b := r.bindings
	changed := b.hostBindingChanged()
	if current := b.current.Load(); current != nil && current.view != nil && !current.held && current.pending == 0 {
		return false, nil
	}
	b.requestRecovery()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-r.stopped:
		return false, context.Canceled
	case <-changed:
		return true, nil
	}
}

func (r *inferenceRightsRecovery) beforeDecision() *inferenceRightsWait {
	_, policy, _ := r.policyWatch()
	var binding <-chan struct{}
	if r.rights != nil && !r.rights.policyOutage {
		binding = r.bindings.hostBindingChanged()
	}
	return &inferenceRightsWait{owner: r, policy: policy, binding: binding}
}

func (*inferenceRightsWait) Error() string { return "rights:unavailable" }

func (w *inferenceRightsWait) AwaitRightsChange(ctx context.Context, first bool, callerChanged <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-w.owner.stopped:
		return false
	default:
	}
	if first && w.binding != nil && ctx.Err() == nil {
		w.owner.bindings.requestRecovery()
	}
	select {
	case <-ctx.Done():
		return false
	case <-w.owner.stopped:
		return false
	case <-w.policy:
	case <-w.binding:
	case <-callerChanged:
	}
	select {
	case <-w.owner.stopped:
		return false
	default:
		return ctx.Err() == nil
	}
}

func (r *inferenceRightsRecovery) decide(ctx context.Context, c *runtimeCredentials, subject inference.Subject, action, resource string) (string, error) {
	var wait *inferenceRightsWait
	host := ""
	if action == inference.ActionComplete {
		if found, hostResource := strings.CutPrefix(resource, "host:"); hostResource {
			host = found
			wait = r.selectedDecision(ctx, host)
		}
	}
	if wait != nil {
		// The request waits for Rights and binding changes itself.
		ctx = context.WithValue(ctx, rightsWaitOwnedKey{}, struct{}{})
	}
	word, err := c.decideInference(ctx, subject, action, resource)
	if wait != nil && err == nil && word == rwire.DecisionOutcomeUnavailable.String() {
		if r.bindings != nil && r.bindings.damagePending(host) {
			return word, nil
		}
		return word, wait
	}
	return word, err
}

func (r *inferenceRightsRecovery) selectedDecision(ctx context.Context, host string) *inferenceRightsWait {
	if _, observing := ctx.(interface{ ObserveRightsRecovery() }); observing {
		if _, selected := enforce.ExpectedHostBinding(ctx, host); selected {
			return r.beforeDecision()
		}
	}
	return nil
}

func (r *inferenceRightsRecovery) standing(ctx context.Context, c *runtimeCredentials, subject inference.Subject, host, credential string) (string, error) {
	var wait *inferenceRightsWait
	if credential == "" {
		wait = r.selectedDecision(ctx, host)
	}
	if wait != nil {
		ctx = context.WithValue(ctx, rightsWaitOwnedKey{}, struct{}{})
	}
	refusal, err := c.standingInference(ctx, subject, host, credential)
	if wait != nil && err != nil {
		if r.bindings != nil && r.bindings.damagePending(host) {
			return "", err
		}
		return "", wait
	}
	return refusal, err
}
