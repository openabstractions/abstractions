package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	resourcewire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	resourceclient "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

type standingFixtureInstrument struct{ fakeInstrument }

func (standingFixtureInstrument) Read(resource string) (instrument.Reading, error) {
	return instrument.Reading{Resource: resource, Capacity: 1024, At: time.Now()}, nil
}

type resourceAdmissionPause struct {
	reached chan struct{}
	resume  chan struct{}
	first   atomic.Bool
	open    sync.Once
}

func newResourceAdmissionPause() *resourceAdmissionPause {
	return &resourceAdmissionPause{reached: make(chan struct{}), resume: make(chan struct{})}
}

func (p *resourceAdmissionPause) hold(ctx context.Context) {
	if p.first.CompareAndSwap(false, true) {
		close(p.reached)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	}
}

func (p *resourceAdmissionPause) release() {
	p.open.Do(func() { close(p.resume) })
}

type admissionInstrument struct {
	standingFixtureInstrument
	ctx      context.Context
	resource string
	phase    string
	pause    *resourceAdmissionPause
}

func (i admissionInstrument) Read(resource string) (instrument.Reading, error) {
	if resource == i.resource && i.phase == "measuring" {
		i.pause.hold(i.ctx)
	}
	read, err := i.standingFixtureInstrument.Read(resource)
	if resource == i.resource && i.phase == "reading-complete" {
		i.pause.hold(i.ctx)
	}
	return read, err
}

type resourceAdmissionSink func(logstore.Record) error

func (f resourceAdmissionSink) Write(record logstore.Record) error { return f(record) }

type resourceAdmissionResult struct {
	outcome string
	lease   *resourcewire.Lease
	asked   []resourcewire.YieldRecord
	err     error
}

func runResourceAdmission(ctx context.Context, c *resourceclient.Client, route string, subject rightswire.Subject, resource string, yield bool) resourceAdmissionResult {
	amount, wait := int64(64), time.Duration(0)
	if yield {
		wait = listen.DefaultFrameTimeout
	}
	switch route {
	case "free":
		out, err := c.AcquireFreeContext(ctx, resource, amount)
		return resourceAdmissionResult{out.Outcome.String(), out.Lease, out.Asked, err}
	case "delegated":
		if !yield {
			amount = 0
		}
		out, err := c.AcquireForContext(ctx, subject, resource, amount, wait)
		return resourceAdmissionResult{out.Outcome.String(), out.Lease, out.Asked, err}
	default:
		out, err := c.AcquireContext(ctx, resource, amount, wait)
		return resourceAdmissionResult{out.Outcome.String(), out.Lease, out.Asked, err}
	}
}

func TestResourceAdmissionJoinsRealRightsChecks(t *testing.T) {
	for _, route := range []string{"plain", "free", "delegated"} {
		for _, change := range []string{"revoke", "block", "expiry"} {
			for _, phase := range []string{"decision", "measuring", "reading-complete", "committed"} {
				t.Run(route+"/"+change+"/"+phase, func(t *testing.T) {
					checkResourceAdmissionChange(t, route, change, phase)
				})
			}
		}
	}
	for _, route := range []string{"plain", "delegated"} {
		t.Run(route+"/block/yield-wait", func(t *testing.T) {
			checkResourceAdmissionChange(t, route, "block", "yield-wait")
		})
	}
}

func checkResourceAdmissionChange(t *testing.T, route, change, phase string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*listen.DefaultFrameTimeout)
	defer cancel()
	callPause, beforeCopy, afterCopy := newResourceAdmissionPause(), newResourceAdmissionPause(), newResourceAdmissionPause()
	r := testRights(t, t.TempDir())
	action := resourceservice.ActionHold
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	self := r.self()
	subject := self
	resource := instrument.Card0
	if route == "delegated" {
		subject.Program = standingProgram(t, t.TempDir())
		resource = resourceservice.ResourceAwake
		if phase == "yield-wait" {
			if err := r.policy.Set(self, action, resource, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	const sentinel = instrument.Memory
	if err := r.policy.Set(self, action, sentinel, true); err != nil {
		t.Fatal(err)
	}
	apply := func() error {
		if change == "block" {
			return r.policy.Set(subject, action, resource, false)
		}
		return r.policy.Revoke(subject, action, resource)
	}
	if change == "expiry" {
		const lifetime = time.Hour
		start := time.Now().UTC()
		var elapsed atomic.Int64
		r.policy.Clock = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
		snapshot, err := r.policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		permit := true
		result, err := r.policy.ChangeRule(snapshot.Revision, subject, action, resource,
			rights.RuleEdit{Permit: &permit, By: self, TTL: lifetime}, func() error { return nil })
		if err != nil || result.Outcome != rightswire.PolicyEditOutcomeApplied {
			t.Fatalf("seed expiring grant: %+v, %v", result, err)
		}
		apply = func() error {
			elapsed.Store(int64(2 * lifetime))
			r.policy.ExpireDue()
			return nil
		}
	} else if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	checkResourceAdmissionWithHost(t, ctx, r, self, subject, resource, sentinel, route, phase,
		callPause, beforeCopy, afterCopy, apply)
}

func checkResourceAdmissionWithHost(t *testing.T, ctx context.Context, r *runtimeRights, self, subject rightswire.Subject,
	resource, sentinel, route, phase string, callPause, beforeCopy, afterCopy *resourceAdmissionPause, change func() error) {
	t.Helper()
	wake := &standInWake{}
	in := admissionInstrument{ctx: ctx, resource: resource, phase: phase, pause: callPause}
	table := resourceservice.NewTable(in, nil, 0)
	composed := &runtimeResources{table: table, path: t.TempDir()}
	options := leaseBookOptions(composed, router.New(), r, wake)
	wantPeer := resourceservice.Subject{Account: self.Account, Program: self.Program}
	hold := options.Hold
	options.Hold = func(ctx context.Context, peer *identity.Peer, action, key string) error {
		err := hold(ctx, peer, action, key)
		if key == resource {
			got, boundErr := resourceservice.SubjectFromPeer(peer)
			if boundErr != nil || got != wantPeer {
				t.Errorf("resource peer=%+v, error=%v; want %+v", got, boundErr, wantPeer)
			}
			if phase == "decision" && err == nil {
				callPause.hold(ctx)
			}
		}
		return err
	}
	// The Rights edit hook below marks the settle pass. Host startup checks
	// of the sentinel run before it and pass through.
	var settling atomic.Bool
	standing := options.Standing
	options.Standing = func(ctx context.Context, who resourceservice.Subject, action, key string) error {
		if settling.Load() && key == sentinel {
			afterCopy.hold(ctx)
		}
		err := standing(ctx, who, action, key)
		if key == resource && route == "delegated" && phase == "decision" && err == nil {
			callPause.hold(ctx)
		}
		return err
	}
	options.Log = slog.New(&recordHandler{sink: resourceAdmissionSink(func(record logstore.Record) error {
		if phase == "committed" && record.Attrs["oa_event"] == "resource.acquired" && record.Attrs["resource"] == resource {
			callPause.hold(ctx)
		}
		return nil
	})})
	book, err := resourceservice.OpenBook(options)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := testPipe("resource-admission", "leases")
	if runtime.GOOS != "windows" {
		endpoint = filepath.Join(shortSocketDir(t), "leases")
	}
	if err := listen.CanEver(endpoint, resourceservice.Bound); err != nil {
		t.Skipf("native Resource binding: %v", err)
	}
	host, err := resourceservice.Listen(endpoint, table)
	if err != nil {
		t.Fatal(err)
	}
	var hostDone chan error
	defer func() {
		callPause.release()
		beforeCopy.release()
		afterCopy.release()
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		if hostDone == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), listen.DefaultFrameTimeout)
		defer cancel()
		if err := awaitPublicationTest(t, cleanup, hostDone, "Resource Host join"); err != nil {
			t.Error(err)
		}
	}()
	if err := host.EnableLeases(book); err != nil {
		t.Fatal(err)
	}
	if err := host.EnableEnforcer(runtimeDownloadWakeEnforcer); err != nil {
		t.Fatal(err)
	}
	hostDone = make(chan error, 1)
	go func() { hostDone <- host.Serve(t.Context()) }()
	client := resourceclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)})
	// The first call may be decided while its image pin is still written;
	// the pin's save reports a change of its own, so the test waits for it
	// before it watches for the edit's report.
	pinReported := make(chan struct{}, 16)
	unhookPin := r.policy.OnChange(func() {
		select {
		case pinReported <- struct{}{}:
		default:
		}
	})
	if lease, err := client.AcquireContext(ctx, sentinel, 1, 0); err != nil || lease.Lease == nil {
		t.Fatalf("acquire the unrelated sentinel lease: %+v, %v", lease, err)
	}
	for r.policy.PinOf(ctx, self).Digest == "" {
		select {
		case <-pinReported:
		case <-ctx.Done():
			t.Fatal("the first call's image pin was never saved")
		}
	}
	unhookPin()
	yield := phase == "yield-wait"
	var holderID string
	if yield {
		lease, err := client.AcquireContext(ctx, resource, 1024, 0)
		if err != nil || lease.Lease == nil {
			t.Fatalf("acquire fixture holder: %+v, %v", lease, err)
		}
		holderID = lease.Lease.ID
	}
	unhookBefore := r.policy.OnChangeChecked(func() error { settling.Store(true); beforeCopy.hold(ctx); return nil })
	unhookResource := recheckLeasesOnChange(r, book)
	defer unhookBefore()
	defer func() {
		beforeCopy.release()
		afterCopy.release()
		unhookResource()
	}()

	reply := make(chan resourceAdmissionResult, 1)
	go func() { reply <- runResourceAdmission(ctx, client, route, subject, resource, yield) }()
	var request string
	if yield {
		page, err := client.Observe(ctx, "", listen.DefaultFrameTimeout)
		if err != nil || len(page.Requests) != 1 || page.Requests[0].Lease != holderID {
			t.Fatalf("native holder observed %+v, %v; want one yield for %s", page, err, holderID)
		}
		request = page.Requests[0].ID
	} else {
		awaitPublicationTest(t, ctx, callPause.reached, phase)
	}
	liveTarget := func() bool {
		for _, lease := range book.Leases() {
			if lease.Resource == resource && lease.ID != holderID {
				return true
			}
		}
		return false
	}
	committed := phase == "committed"
	if got := liveTarget(); got != committed {
		t.Fatalf("live target at %s: %v; want %v", phase, got, committed)
	}
	edited, editDone := make(chan error, 1), make(chan struct{})
	go func() { defer close(editDone); edited <- change() }()
	defer func() {
		callPause.release()
		beforeCopy.release()
		afterCopy.release()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), listen.DefaultFrameTimeout)
		defer cancel()
		awaitPublicationTest(t, cleanup, editDone, "Rights edit join")
	}()
	awaitPublicationTest(t, ctx, beforeCopy.reached, "saved edit before Resource copy")
	if got := r.policy.DecideContext(ctx, subject, resourceservice.ActionHold, resource); got.Outcome == rightswire.DecisionOutcomePermitted {
		t.Fatalf("check started without a refusing rule: %+v", got)
	}
	beforeCopy.release()
	awaitPublicationTest(t, ctx, afterCopy.reached, "Resource copy before Standing")
	select {
	case err := <-edited:
		t.Fatalf("edit returned before Resource check completed: %v", err)
	default:
	}
	if committed {
		afterCopy.release()
		if err := awaitPublicationTest(t, ctx, edited, "settled edit"); err != nil {
			t.Fatal(err)
		}
		callPause.release()
	} else if yield {
		answer, err := client.Answer(ctx, request, resourcewire.YieldAnswerRefused, "")
		if err != nil || !answer.Recorded {
			t.Fatalf("answer the already issued yield: %+v, %v", answer, err)
		}
	} else {
		callPause.release()
	}
	got := awaitPublicationTest(t, ctx, reply, "native Resource call reply")
	want := "not_permitted"
	if committed {
		want = "acquired"
	}
	wantAsked := 0
	if yield {
		wantAsked = 1
	}
	if got.err != nil || got.outcome != want || (got.lease != nil) != committed || len(got.asked) != wantAsked ||
		yield && got.asked[0].Answer != resourceservice.AnswerRefused {
		t.Fatalf("Resource reply at %s: %+v; want %s", phase, got, want)
	}
	if !committed {
		afterCopy.release()
		if err := awaitPublicationTest(t, ctx, edited, "settled edit"); err != nil {
			t.Fatal(err)
		}
	}
	if liveTarget() {
		t.Fatal("a completed Rights check left a refused lease")
	}
	if yield && route == "delegated" {
		holds := book.AwakeHolds()
		if len(holds) != 1 || holds[0].Program != self.Program {
			t.Fatalf("delegated Block changed the native holder: %+v", holds)
		}
		return
	}
	if taken, released := wake.counts(); taken != released || !committed && taken != 0 {
		t.Fatalf("wake after settled edit: taken=%d, released=%d", taken, released)
	}
}

type resourceRestartHost struct {
	host     *resourceservice.Host
	client   *resourceclient.Client
	stopping chan struct{}
	joined   chan struct{}
	err      error
}

func startResourceRestartHost(t *testing.T, table *resourceservice.Table, book *resourceservice.Book) *resourceRestartHost {
	t.Helper()
	endpoint := testPipe("resource-restart", "leases")
	if runtime.GOOS != "windows" {
		endpoint = filepath.Join(shortSocketDir(t), "leases")
	}
	if err := listen.CanEver(endpoint, resourceservice.Bound); err != nil {
		t.Skipf("native Resource binding: %v", err)
	}
	host, err := resourceservice.Listen(endpoint, table)
	if err != nil {
		t.Fatal(err)
	}
	run := &resourceRestartHost{
		host: host, client: resourceclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)}),
		stopping: make(chan struct{}), joined: make(chan struct{}),
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), listen.DefaultFrameTimeout)
		defer cancel()
		awaitPublicationTest(t, ctx, run.joined, "Resource Host join")
		if run.err != nil {
			t.Error(run.err)
		}
	})
	host.OnStopped = func() { close(run.stopping) }
	// Failed host configuration has nothing started to join.
	if err := host.EnableLeases(book); err != nil {
		close(run.joined)
		t.Fatal(err)
	}
	if err := host.EnableEnforcer(runtimeDownloadWakeEnforcer); err != nil {
		close(run.joined)
		t.Fatal(err)
	}
	go func() {
		run.err = host.Serve(t.Context())
		close(run.joined)
	}()
	return run
}

func TestResourceHostStopRejectsPendingAdmissionAndReopensSavedControl(t *testing.T) {
	for _, route := range []string{"plain", "free", "delegated"} {
		t.Run(route, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*listen.DefaultFrameTimeout)
			defer cancel()
			pause := newResourceAdmissionPause()
			defer pause.release()
			state := t.TempDir()
			action := resourceservice.ActionHold
			r := testRights(t, state)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			self := r.self()
			subject, resource := self, instrument.Card0
			if route == "delegated" {
				subject.Program = standingProgram(t, t.TempDir())
				resource = resourceservice.ResourceAwake
			}
			const control = instrument.Memory
			if err := r.policy.Set(self, action, control, true); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(subject, action, resource, true); err != nil {
				t.Fatal(err)
			}

			// The production Host joins its admitted native calls before
			// releasing its Book. The held reading ignores Host cancellation
			// until the fixture releases the ordinary instrument boundary.
			wake := &standInWake{}
			in := admissionInstrument{ctx: ctx, resource: resource, phase: "reading-complete", pause: pause}
			table := resourceservice.NewTable(in, nil, 0)
			composed := &runtimeResources{table: table, path: filepath.Join(state, "resources")}
			options := leaseBookOptions(composed, router.New(), r, wake)
			book, err := resourceservice.OpenBook(options)
			if err != nil {
				t.Fatal(err)
			}
			unhook := recheckLeasesOnChange(r, book)
			closeRights := sync.OnceFunc(func() { unhook(); r.close() })
			t.Cleanup(closeRights)
			old := startResourceRestartHost(t, table, book)
			held, err := old.client.AcquireContext(ctx, control, 1, 0)
			if err != nil || held.Lease == nil {
				t.Fatalf("acquire the valid saved control: %+v, %v", held, err)
			}
			before, err := os.ReadFile(options.Path)
			if err != nil {
				t.Fatal(err)
			}

			reply := make(chan resourceAdmissionResult, 1)
			go func() { reply <- runResourceAdmission(ctx, old.client, route, subject, resource, false) }()
			awaitPublicationTest(t, ctx, pause.reached, "pending native admission measurement")
			if err := old.host.Close(); err != nil {
				t.Fatal(err)
			}
			awaitPublicationTest(t, ctx, old.stopping, "Resource listener stop")
			select {
			case <-old.joined:
				t.Fatal("Host released the Book while its native call was measuring")
			default:
			}
			pause.release()
			awaitPublicationTest(t, ctx, old.joined, "stopped Resource Host")
			if old.err != nil {
				t.Fatal(old.err)
			}
			got := awaitPublicationTest(t, ctx, reply, "stopped native admission")
			if got.lease != nil || got.err == nil && got.outcome != "unavailable" {
				t.Fatalf("pending call committed during Host stop: %+v", got)
			}
			if live := book.Leases(); len(live) != 1 || live[0].ID != held.Lease.ID {
				t.Fatalf("stopped Book lost its control or added a lease: %+v", live)
			}
			if taken, released := wake.counts(); taken != 0 || released != 0 {
				t.Fatalf("pending admission reached wake: taken %d, released %d", taken, released)
			}
			if after, err := os.ReadFile(options.Path); err != nil || string(after) != string(before) {
				t.Fatalf("stopped admission changed the saved Book: %v", err)
			}

			// Only change the rule after stop and its no-grant assertion.
			// Fresh policy and Book instances reopen the same durable state.
			if err := r.policy.Set(subject, action, resource, false); err != nil {
				t.Fatal(err)
			}
			closeRights()
			reopenedRights := testRights(t, state)
			t.Cleanup(reopenedRights.close)
			freshTable := resourceservice.NewTable(standingFixtureInstrument{}, nil, 0)
			freshOptions := leaseBookOptions(&runtimeResources{table: freshTable, path: composed.path},
				router.New(), reopenedRights, &standInWake{})
			startedCheck := make(chan error, 1)
			standing := freshOptions.Standing
			freshOptions.Standing = func(ctx context.Context, who resourceservice.Subject, action, key string) error {
				err := standing(ctx, who, action, key)
				if key == control {
					select {
					case startedCheck <- err:
					default:
					}
				}
				return err
			}
			reopened, err := resourceservice.OpenBook(freshOptions)
			if err != nil {
				t.Fatal(err)
			}
			if live := reopened.Leases(); len(live) != 1 || live[0].ID != held.Lease.ID {
				t.Fatalf("fresh Book did not read the saved control: %+v", live)
			}
			t.Cleanup(recheckLeasesOnChange(reopenedRights, reopened))
			successor := startResourceRestartHost(t, freshTable, reopened)
			if err := awaitPublicationTest(t, ctx, startedCheck, "successor startup Standing"); err != nil {
				t.Fatal(err)
			}
			if change, err := successor.client.RenewContext(ctx, held.Lease.ID); err != nil || !change.Applied {
				t.Fatalf("successor did not keep the authorized control: %+v, %v", change, err)
			}
			savedSubject, err := rights.NormalizeDecisionSubject(subject)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := reopenedRights.policy.OperatorSnapshot()
			block := rightswire.PolicyRule{Subject: savedSubject, Action: action, Resource: resource, Permit: false}
			if err != nil || saved.Revision == "" || !slices.Contains(saved.Rules, block) {
				t.Fatalf("reopened policy did not have the exact saved Block: %v", err)
			}
			refused := runResourceAdmission(ctx, successor.client, route, subject, resource, false)
			if refused.err != nil || refused.outcome != "not_permitted" || refused.lease != nil {
				t.Fatalf("successor did not use the saved Block: %+v", refused)
			}
			if err := reopenedRights.policy.Set(subject, action, resource, true); err != nil {
				t.Fatal(err)
			}
			allowed := runResourceAdmission(ctx, successor.client, route, subject, resource, false)
			if allowed.err != nil || allowed.outcome != "acquired" || allowed.lease == nil ||
				allowed.lease.ID == held.Lease.ID || len(allowed.asked) != 0 {
				t.Fatalf("new admission after the successor's Allow: %+v", allowed)
			}
		})
	}
}

func TestResourceStandingEvaluatedOutcomesRetainOrRevoke(t *testing.T) {
	for _, tc := range []struct {
		outcome             rightswire.DecisionOutcome
		retained, uncertain bool
	}{
		{rightswire.DecisionOutcomePermitted, true, false},
		{rightswire.DecisionOutcomeDenied, false, false},
		{rightswire.DecisionOutcomeNotGranted, false, false},
		{rightswire.DecisionOutcomeUnknownAction, false, false},
		{rightswire.DecisionOutcomeInvalid, true, true},
		{rightswire.DecisionOutcomeForbidden, true, true},
		{rightswire.DecisionOutcomeUnavailable, true, true},
	} {
		t.Run(tc.outcome.String(), func(t *testing.T) {
			current := rightswire.DecisionOutcomePermitted
			who := resourceservice.Subject{Account: "fixture", Program: `C:\fixture\holder.exe`}
			book, err := resourceservice.OpenBook(resourceservice.BookOptions{
				Table: resourceservice.NewTable(standingFixtureInstrument{}, nil, time.Nanosecond),
				Hold:  func(context.Context, *identity.Peer, string, string) error { return nil },
				Standing: func(_ context.Context, subject resourceservice.Subject, _, resource string) error {
					return resourceStandingRefusal(current, subject, resource)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := book.Acquire(t.Context(), who, &identity.Peer{}, instrument.Card0, 64, 0); got.Lease == nil {
				t.Fatal("fixture lease not acquired", got)
			}
			current = tc.outcome
			err = book.RecheckChecked(t.Context())
			if errors.Is(err, resourceservice.ErrPolicyUnavailable) != tc.uncertain || (len(book.Leases()) == 1) != tc.retained {
				t.Fatalf("outcome %s: retained=%v error=%v", tc.outcome, book.Leases(), err)
			}
		})
	}
}

func TestHoldRefusalEvaluatedDecisionOutcomes(t *testing.T) {
	for _, outcome := range rightswire.DecisionOutcomeValues() {
		t.Run(outcome.String(), func(t *testing.T) {
			evaluated := outcome == rightswire.DecisionOutcomePermitted || outcome == rightswire.DecisionOutcomeDenied || outcome == rightswire.DecisionOutcomeNotGranted || outcome == rightswire.DecisionOutcomeUnknownAction
			// Only an evaluated deny keeps an app's memory; any other evaluated
			// outcome asks the holder (RES-L3's switch is on by default), and
			// an outcome never evaluated reads unavailable.
			yielded := yieldRefusal(outcome, `C:\fixture\holder.exe`)
			denied := outcome == rightswire.DecisionOutcomeDenied
			if (yielded == nil) != (evaluated && !denied) || errors.Is(yielded, resourceservice.ErrPolicyUnavailable) == evaluated {
				t.Fatal("yield outcome classification", outcome, yielded)
			}
			if outcome == rightswire.DecisionOutcomePermitted {
				return // A permitted Require returns nil, never a DecisionError.
			}
			refusal := &enforce.DecisionError{Outcome: outcome.String()}
			if evaluated {
				refusal.PolicyRevision = "revision"
			}
			got := holdRefusal(refusal)
			if errors.Is(got, resourceservice.ErrPolicyUnavailable) == evaluated {
				t.Fatalf("outcome %s: evaluated=%v, error=%v", outcome, evaluated, got)
			}
		})
	}
}

// fakeInstrument reports the samples a test writes.
type fakeInstrument struct {
	samples []instrument.Sample
}

func (fakeInstrument) Name() string        { return instrument.NameWindowsGPUCounters }
func (fakeInstrument) Resources() []string { return []string{instrument.Card0} }
func (f fakeInstrument) Read(resource string) (instrument.Reading, error) {
	return instrument.Reading{Resource: resource, Samples: f.samples, At: time.Now()}, nil
}

func statesWithResident() []router.HostState {
	return []router.HostState{
		{Host: "lmstudio", Up: true, Resident: []string{"gemma-4-26b", "qwen3.8-27b"}},
		{Host: "ollama", Up: true},
		{Host: "comfyui", Up: false, Resident: []string{"sdxl"}},
	}
}

// Each host's resident model list is one claimed row of card:0 under that
// host's name, with the model in detail and no amount: the hosts measured on
// this machine report none (CONTRACT.md RES-T3).
func TestHostResidentModelsBecomeClaims(t *testing.T) {
	claims := hostClaims(statesWithResident)()
	if len(claims) != 2 {
		t.Fatalf("claims %+v", claims)
	}
	for _, c := range claims {
		if c.Resource != instrument.Card0 || c.Program != claimedHostPrefix+"lmstudio" || c.Account != "" {
			t.Fatalf("claim %+v", c)
		}
	}
	if claims[0].Detail != "gemma-4-26b" || claims[1].Detail != "qwen3.8-27b" {
		t.Fatalf("claims lost the model names: %+v", claims)
	}
}

// A host that is down claims nothing.
func TestADownHostClaimsNothing(t *testing.T) {
	claims := hostClaims(func() []router.HostState {
		return []router.HostState{{Host: "comfyui", Up: false, Resident: []string{"sdxl"}}}
	})()
	if len(claims) != 0 {
		t.Fatalf("a down host claimed %+v", claims)
	}
}

// A native provider's residents are rows of its own leases; the router's
// resident list for it adds no second claim (MODELHOST-H1, MODELHOST-H10).
func TestANativeHostClaimsNothingBesideItsLease(t *testing.T) {
	claims := hostClaims(func() []router.HostState {
		return []router.HostState{{Host: "modelhost", Up: true, Wire: router.WireNative, Resident: []string{"qwen3.6-35b-a3b"}}}
	})()
	if len(claims) != 0 {
		t.Fatalf("a native host claimed %+v", claims)
	}
}

// The router's residency answer is the table's verified rows, and the claims
// the table also carries stay out of it: the router already reports what each
// host says it holds as that host's resident list.
func TestRouterReadsResidencyFromTheTable(t *testing.T) {
	in := fakeInstrument{samples: []instrument.Sample{
		{PID: 28188, Program: `C:\lms\llama-server.exe`, Account: "S-1-5-21-7-1001", Amount: 21247127552},
		{PID: 50932, Program: `C:\lms\llama-server.exe`, Account: "S-1-5-21-7-1001", Amount: 18560939827},
	}}
	table := resourceservice.NewTable(in, hostClaims(statesWithResident), time.Millisecond)

	r := router.New()
	r.SetResidency(tableResidency{table: table})
	r.Survey()
	_, holders, why, _, _ := r.Residency(false)
	if why != "" {
		t.Fatalf("the table answered and the router recorded %q", why)
	}
	if len(holders) != 2 {
		t.Fatalf("the router read %d rows from the table: %+v", len(holders), holders)
	}
	if holders[0].Program != `C:\lms\llama-server.exe` || holders[0].Account != "S-1-5-21-7-1001" {
		t.Fatalf("row %+v", holders[0])
	}
	// 21247127552 bytes is 19.79 GiB; the measurement's state (c) row.
	if holders[0].GiB != 19.79 || holders[1].GiB != 17.29 {
		t.Fatalf("rows %+v", holders)
	}
}

// A table whose instrument measures nothing leaves the router with no holder
// and no reason: nothing refused, nothing held.
func TestRouterResidencyIsEmptyWhenNothingIsMeasured(t *testing.T) {
	table := resourceservice.NewTable(instrument.None(), hostClaims(statesWithResident), time.Millisecond)
	r := router.New()
	r.SetResidency(tableResidency{table: table})
	r.Survey()
	_, holders, why, _, _ := r.Residency(false)
	if len(holders) != 0 || why != "" {
		t.Fatalf("holders %+v, why %q", holders, why)
	}
}

// A fake host stands in for LM Studio's GET /api/v0/models: one model,
// resident until a test flips it (simulating a yield the host's own API
// answered), read as many times as the test's survey calls ask.
type fakeLMStudio struct {
	loaded int32 // atomic; 1 while the model reads resident
}

func (f *fakeLMStudio) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := "not-loaded"
		if atomic.LoadInt32(&f.loaded) != 0 {
			state = "loaded"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"id": "gemma-4-26b", "type": "llm", "state": state},
		}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A claimed host: row comes from the router's last survey (CONTRACT.md
// RES-T3). A caller that does not ask for fresh keeps the row that survey
// found even after the fake host stops reporting the model resident, the
// same way a model the person unloads in the engine leaves the claim standing
// until something surveys again. fresh asks the table's refresh hook for a new
// survey first, so the row is gone the moment that survey sees it gone.
func TestTableFreshResurveysAHostSoAnUnloadedClaimIsGone(t *testing.T) {
	host := &fakeLMStudio{loaded: 1}
	srv := host.start(t)

	r := router.New(router.LMStudio(srv.URL))
	hosts := func() []router.HostState {
		states, _, _, _, _ := r.Residency(false)
		return states
	}
	table := resourceservice.NewTable(instrument.None(), hostClaims(hosts), time.Hour)
	table.SetRefresh(r.Survey)

	r.Survey() // the startup poll a running runtime would already have done
	state, err := table.Holders(instrument.Card0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Holders) != 1 || state.Holders[0].Program != claimedHostPrefix+"lmstudio" {
		t.Fatalf("expected the loaded model claimed, got %+v", state.Holders)
	}

	// The engine now says the model let go. The router has not surveyed
	// again.
	atomic.StoreInt32(&host.loaded, 0)

	state, err = table.Holders(instrument.Card0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Holders) != 1 {
		t.Fatalf("a read that did not ask for fresh should still show the last survey's claim: %+v", state.Holders)
	}

	state, err = table.Holders(instrument.Card0, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Holders) != 0 {
		t.Fatalf("fresh should have resurveyed and found the claim gone: %+v", state.Holders)
	}
}

// giB rounds to the two decimals the router's residency answer prints.
func TestGiBRoundsToTwoDecimals(t *testing.T) {
	for _, c := range []struct {
		bytes int64
		want  float64
	}{
		{18560939827, 17.29},
		{21247127552, 19.79},
		{0, 0},
		{1 << 30, 1},
	} {
		if got := giB(c.bytes); got != c.want {
			t.Fatalf("giB(%d) = %v, want %v", c.bytes, got, c.want)
		}
	}
}
