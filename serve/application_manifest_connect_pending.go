package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// A person's Connect is a standing grant. A Connect made before the model
// host it names is declared, such as right after install while the runtime
// still reads the stores, writes what it can and holds in the runtime's
// memory the chat rules it deferred. When a host binding publication makes
// that host a local server, the runtime writes those rules alone into the
// same Connect's receipt for the same registration revision. Taking the
// Connect back, removing the app or a new registration drops the pending
// Connect. A runtime restart ends it, and the person presses Connect again.

// connectPendingFile is where an earlier runtime saved pending Connects. The
// runtime deletes it at start and reads nothing from it.
const connectPendingFile = "connect-pending.json"

// pendingConnect is a Connect's registration revision, the chat rules it
// deferred because no local server served their host yet, and how many
// slots its receipt held when it deferred them.
type pendingConnect struct {
	serial   uint64
	Revision string `json:"revision"`
	// Receipt is the id of the Connect act whose rules the deferred ones
	// join.
	Receipt string            `json:"receipt"`
	Rules   []deferredRequest `json:"rules"`
	Held    int               `json:"held"`
}

// deferredRequest is one manifest request a Connect deferred: its action and
// its decoded resource.
type deferredRequest struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

// host is the local server a deferred chat rule waits for.
func (r deferredRequest) host() string {
	name, _ := strings.CutPrefix(r.Resource, "host:")
	return name
}

type pendingConnects struct {
	serial  uint64
	mu      sync.Mutex
	entries map[string]pendingConnect
	// wake tells the watcher a Connect was recorded.
	wake chan struct{}
}

// startPendingConnects deletes the pending Connect record an earlier runtime
// saved in dir, logging one line when there was one, and starts with none.
func startPendingConnects(dir string, report func(error)) *pendingConnects {
	path := filepath.Join(dir, connectPendingFile)
	switch err := os.Remove(path); {
	case err == nil:
		slog.Info("applications: deleted the pending Connect record an earlier runtime saved", "path", path)
	case !errors.Is(err, fs.ErrNotExist) && report != nil:
		report(fmt.Errorf("applications: deleting the pending Connect record an earlier runtime saved: %w", err))
	}
	return &pendingConnects{entries: map[string]pendingConnect{}, wake: make(chan struct{}, 1)}
}

// deferredConnectRules are the manifest's chat requests on a host no local
// server serves yet: the requests connectLegacyRequest leaves out as a
// server OpenAbstractions does not run.
func deferredConnectRules(catalog *rights.DefinitionCatalog, requests []registration.RequestedPermission, facts grants.TierFacts) []deferredRequest {
	if facts.LocalServer == nil {
		return nil
	}
	var rules []deferredRequest
	for _, request := range requests {
		var resource string
		if request.Action != grants.CompleteAction || json.Unmarshal([]byte(request.Resource), &resource) != nil || !catalog.ValidResource(request.Action, resource) {
			continue
		}
		r := deferredRequest{Action: request.Action, Resource: resource}
		if strings.HasPrefix(resource, "host:") && providerName.MatchString(r.host()) && !facts.LocalServer(r.host()) && !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	return rules
}

// note records name's pending Connect for revision, or clears it when no
// rule is left deferred. With existing it changes only a record that still
// names revision, and creates none.
func (p *pendingConnects) note(name, revision, receipt string, rules []deferredRequest, held int, existing bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	current, had := p.entries[name]
	if (len(rules) == 0 || existing) && (!had || current.Revision != revision) {
		return
	}
	if len(rules) == 0 {
		delete(p.entries, name)
		return
	}
	p.serial++
	if existing {
		receipt = current.Receipt
	}
	p.entries[name] = pendingConnect{serial: p.serial, Revision: revision, Receipt: receipt, Rules: slices.Clone(rules), Held: held}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// notePendingConnect records the chat rules a Connect at revision deferred,
// or after a pending apply wrote added of them, the ones still deferred, with
// the slots the receipt holds. A Connect that wrote rules records the count
// it wrote; the receipt is read only when this Connect wrote none. A pending
// apply changes only the record it applied and never creates one.
func (g *applicationV3Gateway) notePendingConnect(ctx context.Context, name, revision, receipt string, requests []registration.RequestedPermission, facts grants.TierFacts, deferred *pendingConnect, added int) error {
	rules := deferredConnectRules(g.policy.policy.Definitions, requests, facts)
	if deferred != nil {
		rules = slices.DeleteFunc(slices.Clone(deferred.Rules), func(r deferredRequest) bool { return !slices.Contains(rules, r) })
		g.pending.note(name, revision, receipt, rules, deferred.Held+added, true)
		return nil
	}
	held := added
	if len(rules) > 0 && added == 0 {
		var err error
		if held, err = g.policy.policy.ConnectReceiptHeld(ctx, name, receipt); err != nil {
			return err
		}
	}
	g.pending.note(name, revision, receipt, rules, held, false)
	return nil
}

// drop clears name's pending Connect when it still names revision.
func (p *pendingConnects) drop(name, revision string) { p.note(name, revision, "", nil, 0, false) }

// forget clears name's pending Connect whatever its revision: the app's
// registration is being removed.
func (p *pendingConnects) forget(name string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.entries, name)
}

// A worker may already have copied a pending request when damage,
// withdrawal or another Connect superseded it.
func (p *pendingConnects) current(name string, e *pendingConnect) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	saved, ok := p.entries[name]
	return ok && saved.serial == e.serial
}

// publishBindings orders damage with the registration holds that write
// Connect rules and enqueue deferred work. Invalidate before publication.
// A displaced publication conservatively requires fresh consent.
func (b *runtimeHostBindings) publishBindings(prior, next *hostBindingPublication) bool {
	for _, host := range next.view {
		if !host.damaged {
			continue
		}
		b.connectMu.Lock()
		defer b.connectMu.Unlock()
		if b.current.Load() != prior {
			return false
		}
		b.damageEpoch.Add(1)
		if p := b.connects.Load(); p != nil {
			p.mu.Lock()
			for name, e := range p.entries {
				if slices.ContainsFunc(e.Rules, func(r deferredRequest) bool { return next.view[r.host()].damaged }) {
					delete(p.entries, name)
				}
			}
			p.mu.Unlock()
		}
		break
	}
	return b.swapCurrent(prior, next)
}

// ready are the pending Connects one of whose hosts is now a local server.
func (p *pendingConnects) ready(local func(string) bool) map[string]pendingConnect {
	if p == nil || local == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]pendingConnect{}
	for name, e := range p.entries {
		if slices.ContainsFunc(e.Rules, func(r deferredRequest) bool { return local(r.host()) }) {
			out[name] = e
		}
	}
	return out
}

// applyPendingConnects writes the deferred rules of each pending Connect
// whose host is now a local server, for the revision the person connected,
// into that Connect's receipt. A changed registration, or a Connect taken
// back, ends the pending Connect.
func (g *applicationV3Gateway) applyPendingConnects(ctx context.Context) {
	if g.asks == nil {
		return
	}
	for name, e := range g.pending.ready(g.asks.tierFacts.LocalServer) {
		result := g.applyManifestConnectFor(ctx, applications.ChangeRequest{Application: name, ExpectedRevision: e.Revision}, ctx.Err, nil, &e)
		switch result.Outcome {
		case applications.ConnectOutcomeApplied, applications.ConnectOutcomeUnchanged:
		case applications.ConnectOutcomeConflict, applications.ConnectOutcomeInvalid:
			g.pending.drop(name, e.Revision)
		default:
			if g.report != nil {
				g.report(fmt.Errorf("applications: the pending Connect of %s: %v %s", name, result.Outcome, result.Reason))
			}
		}
	}
}

// watchPendingConnects applies pending Connects after each host binding
// publication or rights change, and after a Connect is recorded. It ends
// with the runtime's rights recovery.
func (g *applicationV3Gateway) watchPendingConnects(ctx context.Context, recovery *inferenceRightsRecovery) {
	for {
		wait := recovery.beforeDecision()
		g.applyPendingConnects(ctx)
		if !wait.AwaitRightsChange(ctx, false, g.pending.wake) {
			return
		}
	}
}
