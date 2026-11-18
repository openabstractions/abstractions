package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// hostWaitFixture is a published model host whose app the person allowed,
// with the runtime's own host view, Rights policy and decision wait.
type hostWaitFixture struct {
	f        *operatorAllowFixture
	r        *runtimeRights
	p        *runtimeProviders
	name     string
	resource string
	// waits receives each time a decision starts to wait for the view.
	waits chan struct{}
}

func newHostWaitFixture(t *testing.T) *hostWaitFixture {
	t.Helper()
	ctx := t.Context()
	const action = inference.ActionComplete
	f := newOperatorAllowFixture(t, []string{action})
	r := f.a.rights
	t.Cleanup(r.close)
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		report: func(err error) { t.Log(err) }}
	// The runtime's own wiring: the binding view, its wait and the rules'
	// change signal.
	p.hostBindings = &runtimeHostBindings{rights: r}
	bindHostRights(r.policy, p.hostBindings)
	_, stopRecovery := startInferenceRightsRecovery(r, p.hostBindings)
	t.Cleanup(stopRecovery)
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.a.hostBindingOwner = p
	h := &hostWaitFixture{f: f, r: r, p: p, name: "modelhost", waits: make(chan struct{}, 64)}
	wait := r.policy.HostBindingWait
	r.policy.HostBindingWait = func(ctx context.Context, name string) func() error {
		next := wait(ctx, name)
		return func() error {
			h.waits <- struct{}{}
			return next()
		}
	}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: h.name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	if added := p.add(revision, newHostFile(entry, filepath.Join(t.TempDir(), "declarer.exe"))); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("add the model host: %+v", added)
	}
	h.resource = inference.ResourceHost(h.name)
	q := f.question(t, action, h.resource)
	if _, _, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if edit, err := f.a.applyOperatorAllow(ctx, f.panel, f.revision(t), q.ID, ctx.Err); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's Allow: %+v %v", edit, err)
	}
	if got := h.decide(ctx); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the allowed app before any edit: %+v", got)
	}
	h.drainWaits()
	return h
}

func (h *hostWaitFixture) decide(ctx context.Context) rwire.Decision {
	return h.r.policy.DecideContext(ctx, h.f.target, inference.ActionComplete, h.resource)
}

// decideLater starts one chat's decision with a caller time longer than
// the test and reports its answer.
func (h *hostWaitFixture) decideLater(t *testing.T) <-chan rwire.Decision {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	out := make(chan rwire.Decision, 1)
	go func() {
		defer cancel()
		out <- h.decide(ctx)
	}()
	return out
}

func (h *hostWaitFixture) drainWaits() {
	for {
		select {
		case <-h.waits:
		default:
			return
		}
	}
}

// waiting asserts the decision entered the wait for the view and has not
// answered.
func (h *hostWaitFixture) waiting(t *testing.T, answer <-chan rwire.Decision, why string) {
	t.Helper()
	select {
	case <-h.waits:
	case got := <-answer:
		t.Fatalf("%s: the decision answered %+v instead of waiting for the view", why, got)
	case <-time.After(runtimeWait):
		t.Fatalf("%s: the decision never waited", why)
	}
	select {
	case got := <-answer:
		t.Fatalf("%s: the decision answered %+v while the view was withdrawn", why, got)
	default:
	}
}

func decisionAfter(t *testing.T, answer <-chan rwire.Decision, why string) rwire.Decision {
	t.Helper()
	select {
	case got := <-answer:
		return got
	case <-time.After(runtimeWait):
		t.Fatalf("%s: no answer after the publication", why)
		return rwire.Decision{}
	}
}

// A chat allowed by the person decides permitted when a host edit lands
// around its permission check, in both orders: the edit first, then the
// check, which waits for the publication; or the check after the
// publication, which answers at once. The inventory's change of a host's
// models withdraws that host from the view; the check once read it as
// absent and refused the allowed app with rights:not_granted.
func TestHostBoundDecisionWaitsForTheNextPublication(t *testing.T) {
	t.Run("named edit, then the check", func(t *testing.T) {
		h := newHostWaitFixture(t)
		_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
		if finish == nil {
			t.Fatal("no host edit")
		}
		answer := h.decideLater(t)
		h.waiting(t, answer, "named edit")
		finish()
		if got := decisionAfter(t, answer, "named edit"); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("the allowed app after the edit published: %+v", got)
		}
	})
	t.Run("inventory withdrawal, then the check", func(t *testing.T) {
		h := newHostWaitFixture(t)
		finish := h.p.beginHostBindingEdit(t.Context(), "inventory")
		if finish == nil {
			t.Fatal("no host binding edit")
		}
		// The inventory pass read the host with other models: its binding
		// is changing.
		h.p.hostBindings.withdrawChangedHostBindings(nil)
		if got := h.decide(t.Context()); got.Outcome == rwire.DecisionOutcomeNotGranted {
			t.Fatalf("the withdrawn host read as absent: %+v", got)
		}
		h.drainWaits()
		answer := h.decideLater(t)
		h.waiting(t, answer, "inventory withdrawal")
		finish()
		if got := decisionAfter(t, answer, "inventory withdrawal"); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("the allowed app after the inventory published: %+v", got)
		}
	})
	t.Run("the check after the publication", func(t *testing.T) {
		h := newHostWaitFixture(t)
		_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
		finish()
		if got := h.decide(t.Context()); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("the allowed app after the edit: %+v", got)
		}
		select {
		case <-h.waits:
			t.Fatal("a check on a published view waited")
		default:
		}
	})
}

// Several edits in a row keep one chat waiting; it decides on the
// publication after the last of them.
func TestHostBoundDecisionWaitsThroughSeveralEdits(t *testing.T) {
	h := newHostWaitFixture(t)
	_, first := h.p.beginHostAuthorityEdit(t.Context(), h.name)
	answer := h.decideLater(t)
	h.waiting(t, answer, "first edit")
	_, second := h.p.beginHostAuthorityEdit(t.Context(), h.name)
	first()
	_, third := h.p.beginHostAuthorityEdit(t.Context(), "")
	second()
	select {
	case got := <-answer:
		t.Fatalf("the decision answered %+v while an edit was still running", got)
	default:
	}
	third()
	if got := decisionAfter(t, answer, "several edits"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the allowed app after the last edit: %+v", got)
	}
}

// The caller's time ending during an edit answers unavailable: not ready,
// never not granted. A caller with less than the decision read's budget
// left never waits past its own deadline.
func TestHostBoundDecisionAtTheCallersEndIsNotReady(t *testing.T) {
	h := newHostWaitFixture(t)
	_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
	defer finish()
	// The caller has a tenth of the decision read's budget left; the
	// decision step's floor never extends its wait.
	left := decisionBudget / 10
	ctx, cancel := context.WithTimeout(t.Context(), left)
	defer cancel()
	began := time.Now()
	if got := h.decide(ctx); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("the caller's end during an edit: %+v", got)
	}
	if took := time.Since(began); took >= decisionBudget {
		t.Fatalf("a caller with %s left waited %s", left, took)
	}
}

// A request that waits for Rights itself (inference's rights wait) gets the
// unavailable decision at once and keeps its one wait.
func TestHostBoundDecisionOfACallerThatWaitsItselfAnswersAtOnce(t *testing.T) {
	h := newHostWaitFixture(t)
	_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
	defer finish()
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), rightsWaitOwnedKey{}, struct{}{}), runtimeWait)
	defer cancel()
	if got := h.decide(ctx); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("the waiting caller's decision during an edit: %+v", got)
	}
	if ctx.Err() != nil {
		t.Fatal("a caller that waits itself was held until its deadline")
	}
}

// A check made inside the edit that withdrew the view never waits for that
// edit: it answers unavailable at once.
func TestHostBoundDecisionInsideItsEditDoesNotWait(t *testing.T) {
	h := newHostWaitFixture(t)
	edit, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
	defer finish()
	ctx, cancel := context.WithTimeout(edit, runtimeWait)
	defer cancel()
	if got := h.decide(ctx); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("the check inside the edit: %+v", got)
	}
	if ctx.Err() != nil {
		t.Fatal("the check inside the edit waited for its own edit")
	}
}

// An edit whose caller gave up still publishes the view as it stands, and a
// view withdrawn with no edit left is published again by the recovery
// refresh a waiting check asks for: no check waits for a publication that
// never comes.
func TestHostBoundDecisionSeesAPublicationAfterAFailedEdit(t *testing.T) {
	t.Run("cancelled edit", func(t *testing.T) {
		h := newHostWaitFixture(t)
		caller, cancel := context.WithCancel(t.Context())
		_, finish := h.p.beginHostAuthorityEdit(caller, h.name)
		answer := h.decideLater(t)
		h.waiting(t, answer, "cancelled edit")
		cancel()
		finish()
		if got := decisionAfter(t, answer, "cancelled edit"); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("the allowed app after a cancelled edit: %+v", got)
		}
	})
	t.Run("withdrawn with no edit left", func(t *testing.T) {
		h := newHostWaitFixture(t)
		b := h.p.hostBindings
		b.recovery = make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.recover(ctx, func(ctx context.Context) {
				if err := h.p.reconcileHostBindingsRead(ctx, false, true); err != nil && ctx.Err() == nil {
					t.Error(err)
				}
			})
		}()
		t.Cleanup(func() { cancel(); <-done })
		b.withdrawChangedHostBindings(nil)
		answer := h.decideLater(t)
		if got := decisionAfter(t, answer, "withdrawn view"); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("the allowed app after the recovery publication: %+v", got)
		}
	})
}

// The wait opens nothing: a permission the person takes back during the
// edit, and a host the edit removes for good, decide on the state read
// after the publication.
func TestHostBoundDecisionReadsAfreshAfterThePublication(t *testing.T) {
	t.Run("permission taken back", func(t *testing.T) {
		h := newHostWaitFixture(t)
		_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
		answer := h.decideLater(t)
		h.waiting(t, answer, "taken back")
		if err := h.r.policy.Revoke(h.f.target, inference.ActionComplete, h.resource); err != nil {
			t.Fatal(err)
		}
		finish()
		if got := decisionAfter(t, answer, "taken back"); got.Outcome == rwire.DecisionOutcomePermitted || got.Outcome == rwire.DecisionOutcomeUnavailable {
			t.Fatalf("a permission taken back during the edit: %+v", got)
		}
	})
	t.Run("permission taken back, no publication", func(t *testing.T) {
		h := newHostWaitFixture(t)
		_, finish := h.p.beginHostAuthorityEdit(t.Context(), h.name)
		defer finish()
		answer := h.decideLater(t)
		h.waiting(t, answer, "taken back, edit running")
		if err := h.r.policy.Revoke(h.f.target, inference.ActionComplete, h.resource); err != nil {
			t.Fatal(err)
		}
		// The edit is still running: the change of the rules alone answers.
		if got := decisionAfter(t, answer, "taken back, edit running"); got.Outcome != rwire.DecisionOutcomeNotGranted {
			t.Fatalf("a permission taken back while the view was withdrawn: %+v", got)
		}
	})
	t.Run("host removed", func(t *testing.T) {
		h := newHostWaitFixture(t)
		_, finish := h.p.beginHostAuthorityEdit(t.Context(), "")
		answer := h.decideLater(t)
		h.waiting(t, answer, "host removed")
		_, revision, err := h.p.read()
		if err != nil {
			t.Fatal(err)
		}
		if out := h.p.remove(revision, h.name); out.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatalf("remove the host: %+v", out)
		}
		finish()
		if got := decisionAfter(t, answer, "host removed"); got.Outcome == rwire.DecisionOutcomePermitted || got.Outcome == rwire.DecisionOutcomeUnavailable {
			t.Fatalf("a host removed during the edit: %+v", got)
		}
	})
}

// A request routed to a binding the serving view does not name yet waits
// for the view: the route is ahead of the publication. The check answers by
// the binding it was routed to, and the caller's end answers not ready,
// never not granted. A route to the published binding answers at once.
func TestHostBoundDecisionRoutedAheadOfTheViewWaits(t *testing.T) {
	h := newHostWaitFixture(t)
	published, known := h.p.hostBindings.currentHostBinding(h.name)
	if !known || published == "" {
		t.Fatalf("the published binding: %q %v", published, known)
	}
	routed := enforce.WithExpectedHostBinding(t.Context(), h.name, published)
	if got := h.decide(routed); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("a request routed to the published binding: %+v", got)
	}
	// A binding nothing routes is never on its way: refused at once.
	unrouted := enforce.WithExpectedHostBinding(t.Context(), h.name, published+"-next")
	if got := h.decide(unrouted); got.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("a request routed to a binding nothing routes: %+v", got)
	}
	select {
	case <-h.waits:
		t.Fatal("a request routed to a binding nothing routes waited")
	default:
	}
	// The router routes the next binding before the view publishes it.
	h.p.hostBindings.router = router.New(&router.Host{Name: h.name, BindingID: published + "-next"})
	ahead, cancel := context.WithTimeout(enforce.WithExpectedHostBinding(t.Context(), h.name, published+"-next"), decisionBudget)
	defer cancel()
	if got := h.decide(ahead); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a request routed ahead of the view: %+v", got)
	}
	select {
	case <-h.waits:
	default:
		t.Fatal("a request routed ahead of the view did not wait for it")
	}
}
