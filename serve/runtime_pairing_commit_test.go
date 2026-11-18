package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	askbook "github.com/openabstractions/abstraction-asks/go"
	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestPairingOwnedCeremonyWaitsForReconciliation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	makeSide := func(id, binding string) (*runtimePairing, *pairingOperation) {
		a, _ := firstUseBook(t)
		a.rights = testRights(t, t.TempDir())
		p := &runtimePairing{ctx: ctx, state: pairingStateFixture(t), rights: a.rights, asks: a,
			services: &runtimeInference{providers: &runtimeProviders{dir: t.TempDir(), changes: make(chan struct{})}},
			started:  time.Now(), ops: map[string]*pairingOperation{}, gate: watch.NewGate(watch.DefaultWaiters)}
		opCtx, opCancel := context.WithCancel(ctx)
		t.Cleanup(opCancel)
		op := &pairingOperation{id: id, ctx: opCtx, cancel: opCancel, expires: 120000,
			preparation: mwire.MachinePreparation{BindingName: binding, Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindNone}}
		p.ops[id], p.active = op, id
		return p, op
	}
	a, ao := makeSide("owned-a", "peer-b")
	b, bo := makeSide("owned-b", "peer-a")
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	secret := sha256.Sum256([]byte("one accepted fixture invitation"))
	done := make(chan error, 2)
	// Hold the same owner lock reconciliation uses across both first reads.
	a.state.mu.Lock()
	b.state.mu.Lock()
	go func() { err := a.ceremony(ao, left, secret, true); a.end(ao, err); done <- err }()
	go func() { err := b.ceremony(bo, right, secret, false); b.end(bo, err); done <- err }()
	select {
	case err := <-done:
		a.state.mu.Unlock()
		b.state.mu.Unlock()
		t.Fatalf("owned ceremony refused reconciliation: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	a.state.mu.Unlock()
	b.state.mu.Unlock()
	for _, side := range []struct {
		p  *runtimePairing
		op *pairingOperation
	}{{a, ao}, {b, bo}} {
		for {
			side.p.mu.Lock()
			question := side.op.question
			side.p.mu.Unlock()
			if question != "" {
				history, _, err := side.p.asks.book.ApplicationHistoryScoped()
				if err != nil || len(history) != 1 || history[0].Record.ID != question {
					t.Fatalf("one owned question: %+v %v", history, err)
				}
				if _, outcome, err := side.p.asks.book.AnswerApplication(question, "once"); err != nil || outcome != "answered" {
					t.Fatalf("native fixture answer: %s %v", outcome, err)
				}
				break
			}
			select {
			case err := <-done:
				t.Fatalf("ceremony ended before its question: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if ao.preview.Check != bo.preview.Check || ao.preview.Transcript != bo.preview.Transcript {
		t.Fatal("single-attempt native checks differ")
	}
	for _, p := range []*runtimePairing{a, b} {
		_, peers, err := p.state.snapshot(ctx)
		if err != nil || len(peers) != 1 {
			t.Fatalf("owned pins: %+v %v", peers, err)
		}
		for _, peer := range peers {
			if peer.State != "active" {
				t.Fatal("owned pin remained inactive")
			}
		}
	}
}

func TestPairingCancelledOwnedWaitLeavesStateUnchanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &runtimePairing{ctx: context.Background(), state: pairingStateFixture(t), ops: map[string]*pairingOperation{}, gate: watch.NewGate(watch.DefaultWaiters)}
	op := &pairingOperation{id: "cancelled-owned-wait", ctx: ctx, cancel: cancel}
	p.ops[op.id], p.active = op, op.id
	before, err := os.ReadFile(p.state.path)
	if err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer right.Close()
	p.state.mu.Lock()
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		err := p.ceremony(op, left, [32]byte{}, true)
		done <- err
		p.end(op, err)
		close(ended)
	}()
	select {
	case err := <-done:
		p.state.mu.Unlock()
		t.Fatalf("owned wait ended before cancellation: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			p.state.mu.Unlock()
			t.Fatalf("cancelled wait: %v", err)
		}
	case <-testWait(t):
		p.state.mu.Unlock()
		t.Fatal("cancelled operation waited for reconciliation release")
	}
	// The acquisition is cancelled. The worker still owes its existing owned
	// cleanup before publishing a terminal observation.
	select {
	case <-ended:
		p.state.mu.Unlock()
		t.Fatal("cancelled terminal preceded owned cleanup")
	case <-time.After(50 * time.Millisecond):
	}
	p.state.mu.Unlock()
	select {
	case <-ended:
	case <-testWait(t):
		t.Fatal("cancelled worker did not finish after owned cleanup")
	}
	after, err := os.ReadFile(p.state.path)
	if err != nil || string(after) != string(before) || op.phase != mwire.MachinePhaseCancelled {
		t.Fatalf("cancelled wait changed state: phase=%s err=%v", op.phase, err)
	}
}

// The fixture uses the actual local Book/native answer and durable pin owner.
// The transport completion is supplied by the separate authenticated /2 owner.
func TestPairingCommittedRefreshPreservesPaired(t *testing.T) {
	for _, mode := range []string{"busy_refresh", "busy_stage", "clean_refresh", "changed_native_consent", "grant", "grant_with_report_error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			state := pairingStateFixture(t)
			rights := testRights(t, t.TempDir())
			asks, book := firstUseBook(t)
			asks.rights = rights
			providers := &runtimeProviders{dir: t.TempDir(), changes: make(chan struct{})}
			var reports []error
			p := &runtimePairing{ctx: ctx, state: state, rights: rights, asks: asks, services: &runtimeInference{providers: providers}, report: func(err error) { reports = append(reports, err) }, started: time.Now(), ops: map[string]*pairingOperation{}, gate: watch.NewGate(watch.DefaultWaiters)}
			providers.setPairedHosts(p.pairedHosts)
			localTLS, _, err := state.identity(ctx)
			if err != nil {
				t.Fatal(err)
			}
			localCert, err := x509.ParseCertificate(localTLS.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			peerCert, transcript := pairingStatePeer(t)
			keys := remote.PairKeys{Role: 1, LocalKey: sha256.Sum256(localCert.RawSubjectPublicKeyInfo), PeerKey: sha256.Sum256(peerCert.RawSubjectPublicKeyInfo)}
			preparation := mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindNone, BindingName: "peer"}
			responsePreparation := mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindNone, BindingName: "local"}
			granted := mode == "grant" || mode == "grant_with_report_error"
			if granted {
				rights.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
				if err := rights.install([]string{remoteServeAction, inference.ActionComplete, routerservice.ActionInventory}, nil); err != nil {
					t.Fatal(err)
				}
				// configure enabled revision decisions under the runtime's own
				// label. A host-bound Allow saves against the host view.
				file := newHostFile(iwire.HostEntry{Name: "ollama", Kind: "ollama", Base: "http://127.0.0.1:12345"}, "fixture")
				file.Source = declarationSourceProduct
				providers.products = func(context.Context) []providerFile { return []providerFile{file} }
				serveFixtureHostBinding(t, rights.policy)
				preparation.Offer = mwire.MachineScopeKindOneHostInference
				preparation.OfferHost = "ollama"
				preparation.NormalServiceAddress = "127.0.0.1:12346"
				responsePreparation.Request = mwire.MachineScopeKindOneHostInference
			}
			initiator, err := preparePairingProposal(preparation, keys)
			if err != nil {
				t.Fatal(err)
			}
			responder, err := preparePairingProposal(responsePreparation, remote.PairKeys{Role: 2, LocalKey: keys.PeerKey, PeerKey: keys.LocalKey})
			if err != nil {
				t.Fatal(err)
			}
			view := remote.PairView{Role: 1, LocalKey: keys.LocalKey, PeerKey: keys.PeerKey, Transcript: transcript, Check: "123456", InitiatorProposal: initiator, ResponderProposal: responder}
			opCtx, opCancel := context.WithCancel(ctx)
			defer opCancel()
			op := &pairingOperation{id: "committed-refresh", ctx: opCtx, cancel: opCancel, preparation: preparation, expires: 120000}
			p.ops[op.id], p.active = op, op.id
			if err = p.show(op, view); err != nil {
				t.Fatal(err)
			}
			if _, outcome, err := book.AnswerApplication(op.question, "once"); err != nil || outcome != "answered" {
				t.Fatalf("native answer: %s %v", outcome, err)
			}
			var notifications int
			state.onChanged = func() {
				notifications++
				if op.localYes || op.phase != mwire.MachinePhaseAwaitingPerson {
					t.Fatalf("confirmation published before its notification: %+v", op)
				}
				if _, _, err := state.snapshot(ctx); err != nil {
					t.Fatalf("Pairing was locked during its notification: %v", err)
				}
				found, err := book.WithApplicationRecordContext(ctx, op.question, func(record askbook.Record, _ string, _ []string) error {
					if record.Option != "once" {
						t.Fatalf("notification saw a different Book answer: %q", record.Option)
					}
					return nil
				})
				if !found || err != nil {
					t.Fatalf("Book was unavailable during the notification: %v %v", found, err)
				}
			}
			if yes, err := p.confirm(op, view); err != nil || !yes {
				t.Fatalf("native confirmation: %v %v", yes, err)
			}
			state.onChanged = nil
			if notifications != 1 || !op.localYes || op.phase != mwire.MachinePhaseConsentSent {
				t.Fatalf("confirmation and notification: %d %v %s", notifications, op.localYes, op.phase)
			}
			revision, _ := pairingStateRead(t, state)
			candidate := remote.PairCandidate{Certificate: peerCert, View: view}
			if mode == "busy_stage" {
				state.mu.Lock()
				staged := make(chan struct {
					revision uint64
					err      error
				}, 1)
				go func() {
					v, e := state.stageCompleted(ctx, revision, candidate, *op.consent, p.currentOperation(op))
					staged <- struct {
						revision uint64
						err      error
					}{v, e}
				}()
				select {
				case result := <-staged:
					state.mu.Unlock()
					t.Fatalf("owned stage refused reconciliation: %v", result.err)
				case <-time.After(50 * time.Millisecond):
				}
				state.mu.Unlock()
				result := <-staged
				revision, err = result.revision, result.err
			} else {
				revision, err = state.stageCompleted(ctx, revision, candidate, *op.consent)
			}
			if err != nil {
				t.Fatal(err)
			}
			key := pairingKey(peerCert)
			calls := 0
			lockBusy := mode == "busy_refresh"
			var order []string
			checkReleased := func() {
				t.Helper()
				_, peers, err := state.snapshot(ctx)
				if err != nil || peers[key].State != "active" {
					t.Fatalf("callback did not see saved pairing state: %+v %v", peers[key], err)
				}
				found, err := book.WithApplicationRecordContext(ctx, op.question, func(askbook.Record, string, []string) error { return nil })
				if err != nil || !found {
					t.Fatalf("callback could not read the Book: %v %v", found, err)
				}
			}
			state.onChanged = func() {
				order = append(order, "pairing notification")
				checkReleased()
			}
			reportFailed := errors.New("fixture checked pass failed")
			stopReport := rights.policy.OnChangeChecked(func() error {
				order = append(order, "Rights report")
				checkReleased()
				if mode == "grant_with_report_error" {
					return reportFailed
				}
				return nil
			})
			defer stopReport()
			providers.remotesChanged = func() error {
				order = append(order, "paired refresh")
				calls++
				current, peers, err := state.snapshot(ctx)
				if err != nil || peers[key].State != "active" || current != revision+1 {
					t.Fatalf("refresh preceded durable activation: %d %+v %v", current, peers[key], err)
				}
				if lockBusy {
					// Reproduce a concurrent TLS client-roots read holding the pair mutex
					// only after activation committed: the host aggregation waits for
					// that reader to release it.
					state.mu.Lock()
					go state.mu.Unlock()
				}
				_, err = routerHosts(providers)
				return err
			}
			if mode == "changed_native_consent" {
				op.consent.TextHash = strings.Repeat("f", 64)
			}
			err = p.activate(op, key)
			p.end(op, err)
			current, peers, readErr := state.snapshot(ctx)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "changed_native_consent" {
				if err == nil || op.phase != mwire.MachinePhaseUncertain || peers[key].State != "inactive" || current != revision || calls != 0 || len(order) != 0 {
					t.Fatalf("precommit failure changed authority: err=%v phase=%s peer=%+v revision=%d calls=%d", err, op.phase, peers[key], current, calls)
				}
				return
			}
			wantOrder := []string{"pairing notification", "paired refresh"}
			if granted {
				wantOrder = []string{"pairing notification", "Rights report", "paired refresh"}
				applied, readErr := rights.policy.AppliedFirstUseAllow(op.question)
				if readErr != nil || !applied {
					t.Fatalf("the exact Rights receipt was lost: %v %v", applied, readErr)
				}
			}
			if !slices.Equal(order, wantOrder) {
				t.Fatalf("activation callback order: got %v, want %v", order, wantOrder)
			}
			if mode == "grant_with_report_error" {
				if !errors.Is(err, reportFailed) || op.phase != mwire.MachinePhaseUncertain || op.reason != "outcome_unknown" {
					t.Fatalf("report failure improved the reply: err=%v phase=%s reason=%s", err, op.phase, op.reason)
				}
			} else if err != nil || op.phase != mwire.MachinePhasePaired || op.reason != "" {
				t.Fatalf("durably active pair lost its terminal result: err=%v phase=%s reason=%s", err, op.phase, op.reason)
			}
			if current != revision+1 || op.revision != strconv.FormatUint(current, 10) || peers[key].State != "active" || calls != 1 {
				t.Fatalf("activation commit/revision: %d %+v calls=%d", current, peers[key], calls)
			}
			if mode == "busy_refresh" && len(reports) != 0 {
				t.Fatalf("a refresh that waited for the busy state reported failure: %v", reports)
			}
			if mode == "clean_refresh" && len(reports) != 0 {
				t.Fatalf("clean refresh reported failure: %v", reports)
			}
			lockBusy = false
			if err := providers.pairedChanged(); err != nil || calls != 2 {
				t.Fatalf("existing refresh owner could not retry committed state: calls=%d err=%v", calls, err)
			}
			if err = p.activate(op, key); err == nil {
				t.Fatal("terminal activation replay committed twice")
			}
			after, _ := pairingStateRead(t, state)
			if after != current || calls != 2 {
				t.Fatal("activation replay changed state or refreshed again")
			}
		})
	}
}

// Use the runtime's Book and durable activation, with the authenticated
// transport's completed candidate supplied by the existing isolated fixture.
func TestOneHostPairingFollowsTheApprovedHostBinding(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	f := newDeclarerFixture(t)
	t.Cleanup(f.r.close)
	if err := f.r.install([]string{remoteServeAction, routerservice.ActionInventory, inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.r.policy.EnableRevisionDecisions("pairing-host-fixture@1"); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, f.p, f.r)
	panel := f.program("Abstraction Panel.exe")
	d := setupDeclaration(product.ModelHost, f.program("modelhostd.exe"), t.TempDir())
	d.Contracts, d.Resources, d.Models = []string{inference.Contract}, []string{"profile:chat"}, []string{"fixture-chat"}
	f.declare(t, panel, d)

	readBinding := func(want wire.ProductStanding) string {
		t.Helper()
		standing, file := f.listed(t, d.Name)
		binding, known := f.p.hostBindings.currentHostBinding(d.Name)
		if standing != want || !known || binding == "" || binding != file.bindingID() {
			t.Fatalf("host standing %s, binding %q, known %t", standing, binding, known)
		}
		return binding
	}
	before := readBinding(wire.ProductStandingProduct)
	state := pairingStateFixture(t)
	asks, book := firstUseBook(t)
	asks.rights = f.r
	p := &runtimePairing{ctx: ctx, state: state, rights: f.r, asks: asks, services: &runtimeInference{providers: f.p},
		report: f.p.report, started: time.Now(), ops: map[string]*pairingOperation{}, gate: watch.NewGate(watch.DefaultWaiters)}
	f.p.setPairedHosts(p.pairedHosts)
	localTLS, _, err := state.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	localCert, err := x509.ParseCertificate(localTLS.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	peerCert, transcript := pairingStatePeer(t)
	keys := remote.PairKeys{Role: 1, LocalKey: sha256.Sum256(localCert.RawSubjectPublicKeyInfo), PeerKey: sha256.Sum256(peerCert.RawSubjectPublicKeyInfo)}
	preparation := mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindOneHostInference,
		OfferHost: d.Name, NormalServiceAddress: "127.0.0.1:37129", BindingName: "peer"}
	initiator, err := preparePairingProposal(preparation, keys)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindOneHostInference,
		Offer: mwire.MachineScopeKindNone, BindingName: "local"}, remote.PairKeys{Role: 2, LocalKey: keys.PeerKey, PeerKey: keys.LocalKey})
	if err != nil {
		t.Fatal(err)
	}
	view := remote.PairView{Role: 1, LocalKey: keys.LocalKey, PeerKey: keys.PeerKey, Transcript: transcript, Check: "123456",
		InitiatorProposal: initiator, ResponderProposal: responder}
	opCtx, stop := context.WithCancel(ctx)
	defer stop()
	op := &pairingOperation{id: "one-host-binding", ctx: opCtx, cancel: stop, preparation: preparation, expires: 120000}
	p.ops[op.id], p.active = op, op.id
	if err = p.show(op, view); err != nil {
		t.Fatal(err)
	}
	if _, outcome, err := book.AnswerApplication(op.question, "once"); err != nil || outcome != "answered" {
		t.Fatalf("native answer: %s %v", outcome, err)
	}
	if yes, err := p.confirm(op, view); err != nil || !yes {
		t.Fatalf("native confirmation: %v %v", yes, err)
	}
	revision, _ := pairingStateRead(t, state)
	if _, err = state.stageCompleted(ctx, revision, remote.PairCandidate{Certificate: peerCert, View: view}, *op.consent, p.currentOperation(op)); err != nil {
		t.Fatal(err)
	}
	key := pairingKey(peerCert)
	err = p.activate(op, key)
	p.end(op, err)
	if err != nil || op.phase != mwire.MachinePhasePaired {
		t.Fatalf("native activation: %s %v", op.phase, err)
	}
	_, peers := pairingStateRead(t, state)
	peer := peers[key]
	if peer.State != "active" || peer.MinimumRevision == "" || peer.RightsEffect != op.question {
		t.Fatalf("pairing did not retain the approved Rights receipt: %+v", peer)
	}

	assertRemote := func(action, resource string, want rwire.DecisionOutcome) {
		t.Helper()
		admit := func(live remote.Peer) error { return state.admitContext(ctx, live) }
		if got := f.r.decideRemote(ctx, pairingStateAdmission(peerCert), admit, action, resource, peer.MinimumRevision); got.Outcome != want {
			t.Fatalf("paired %s on %s: %+v, want %s", action, resource, got, want)
		}
	}
	resource := inference.ResourceHost(d.Name)
	assertRemote(inference.ActionComplete, resource, rwire.DecisionOutcomePermitted)
	d.Arguments = append(d.Arguments, "--idle", "10m")
	f.declare(t, panel, d)
	upgraded := readBinding(wire.ProductStandingProduct)
	if upgraded == before {
		t.Fatal("product upgrade did not change the binding")
	}
	assertRemote(inference.ActionComplete, resource, rwire.DecisionOutcomePermitted)

	f.declare(t, f.program("openabstractions.exe"), d)
	if readBinding(wire.ProductStandingThirdParty) == upgraded {
		t.Fatal("another declarer did not publish a different binding")
	}
	assertRemote(inference.ActionComplete, resource, rwire.DecisionOutcomeNotGranted)
	assertRemote(remoteServeAction, "account", rwire.DecisionOutcomePermitted)
}
