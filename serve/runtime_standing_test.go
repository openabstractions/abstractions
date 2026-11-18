package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/adapters/go/realtime"
	websocket "github.com/openabstractions/abstraction-inference/adapters/go/testsocket"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	resourcewire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// standingProgram is a stand-in program file under dir, as a rule names it.
func standingProgram(t *testing.T, dir string) string {
	t.Helper()
	program := filepath.Join(dir, "app.exe")
	if err := os.WriteFile(program, []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

func TestRuntimeDecisionAdaptersShareEvaluatedSet(t *testing.T) {
	for _, outcome := range rwire.DecisionOutcomeValues() {
		t.Run(outcome.String(), func(t *testing.T) {
			evaluated := outcome == rwire.DecisionOutcomePermitted || outcome == rwire.DecisionOutcomeDenied || outcome == rwire.DecisionOutcomeNotGranted || outcome == rwire.DecisionOutcomeUnknownAction
			authorized := credentialBatchAuthorization(rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeChecked, Revision: "revision", Outcomes: []rwire.DecisionOutcome{outcome}})
			want := credentials.AuthorizationUnavailable
			if outcome == rwire.DecisionOutcomePermitted {
				want = credentials.Authorized
			} else if evaluated {
				want = credentials.AuthorizationDenied
			}
			if authorized.Outcome != want || authorized.RightsOutcome != outcome.String() {
				t.Fatal("credential mapping", authorized)
			}
			word, err := standingWord("rights:", outcome)
			if (err == nil) != evaluated || (word == "") != (outcome == rwire.DecisionOutcomePermitted || !evaluated) {
				t.Fatal("standing mapping", word, err)
			}
			permit, err := messagePartyPermit(outcome)
			if permit != (outcome == rwire.DecisionOutcomePermitted) || (err == nil) != (evaluated && outcome != rwire.DecisionOutcomeUnknownAction) {
				t.Fatal("message party mapping", permit, err)
			}
			decision := rwire.Decision{Outcome: outcome}
			if evaluated {
				decision.PolicyRevision = "revision"
			}
			err = remoteDecisionError(decision)
			if outcome == rwire.DecisionOutcomePermitted {
				if err != nil {
					t.Fatal("remote permit refused", err)
				}
			} else {
				var refusal *fwire.ServiceError
				want := fwire.ServiceErrorCode("unavailable")
				if evaluated {
					want = fwire.ServiceErrorCode("forbidden")
				}
				if !errors.As(err, &refusal) || refusal.Code != want {
					t.Fatal("remote refusal mapping", err)
				}
			}
		})
	}
}

// RES-L7, RIGHTS-R23: blocking a program's hold on a card ends its card lease
// before the Block returns, through the runtime's rights change hook, and the
// lease's next renewal is refused. Removing the Block lets the next acquire
// through again; a removed rule alone (no default permits hold) refuses the
// next renewal as well.
func TestBlockingCardHoldEndsTheProgramsCardLease(t *testing.T) {
	dir := t.TempDir()
	r := testRights(t, dir)
	if err := r.install([]string{resourceservice.ActionHold}, nil); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: standingProgram(t, dir)}
	who := resourceservice.Subject{Account: subject.Account, Program: subject.Program}

	composed := composeResources("", router.New(), nil, nil, func(error) {})
	t.Cleanup(composed.close)
	composed.path = t.TempDir()
	options := leaseBookOptions(composed, router.New(), r, &standInWake{})
	// The test's peers carry no identity: Hold decides for the subject the
	// test acquires as, through the same in-process policy.
	options.Hold = func(ctx context.Context, _ *identity.Peer, action, resource string) error {
		if d := r.decide(ctx, subject, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
			return errors.New(d.Outcome.String())
		}
		return nil
	}
	book, err := resourceservice.OpenBook(options)
	if err != nil {
		t.Fatal(err)
	}
	recheckLeasesOnChange(r, book)
	cardLeases := func() int {
		n := 0
		for _, lease := range book.Leases() {
			if lease.Resource == instrument.Card0 {
				n++
			}
		}
		return n
	}

	if err := r.policy.Set(subject, resourceservice.ActionHold, instrument.Card0, true); err != nil {
		t.Fatal(err)
	}
	acquired := book.Acquire(context.Background(), who, &identity.Peer{}, instrument.Card0, 1<<20, 0)
	if acquired.Lease == nil {
		t.Fatalf("card lease read %s", acquired.Outcome)
	}
	if !book.Renew(who, acquired.Lease.ID).Applied {
		t.Fatal("a permitted card lease did not renew")
	}
	// Block: the person's Don't allow in the Panel.
	if err := r.policy.Set(subject, resourceservice.ActionHold, instrument.Card0, false); err != nil {
		t.Fatal(err)
	}
	if n := cardLeases(); n != 0 {
		t.Fatalf("the Block left %d card leases", n)
	}
	if book.Renew(who, acquired.Lease.ID).Applied {
		t.Fatal("the blocked card lease renewed")
	}
	if again := book.Acquire(context.Background(), who, &identity.Peer{}, instrument.Card0, 1<<20, 0); again.Outcome != resourcewire.AcquireOutcomeNotPermitted {
		t.Fatalf("the next card acquire read %s", again.Outcome)
	}

	// A revoke that removes the permit, with no change hook in between: the
	// next renewal decides again by itself.
	if err := r.policy.Set(subject, resourceservice.ActionHold, instrument.Card0, true); err != nil {
		t.Fatal(err)
	}
	second := book.Acquire(context.Background(), who, &identity.Peer{}, instrument.Card0, 1<<20, 0)
	if second.Lease == nil {
		t.Fatalf("card lease after the permit read %s", second.Outcome)
	}
	if err := r.policy.Revoke(subject, resourceservice.ActionHold, instrument.Card0); err != nil {
		t.Fatal(err)
	}
	if book.Renew(who, second.Lease.ID).Applied {
		t.Fatal("a card lease renewed after its permit was removed")
	}
}

// countingRechecker records each Recheck the rights change hook makes.
type countingRechecker struct{ calls atomic.Int64 }

func (c *countingRechecker) RecheckChecked(context.Context) error { c.calls.Add(1); return nil }

type checkedRecheckFunc func(context.Context) error

func (f checkedRecheckFunc) RecheckChecked(ctx context.Context) error { return f(ctx) }

func TestCheckedStandingCapturedCallbackCannotActAfterClose(t *testing.T) {
	ctx, done := testWaitContext(t, t.Context())
	defer done()
	r := testRights(t, t.TempDir())
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	r.policy.OnChange(func() { close(entered); <-release })
	provider := &countingRechecker{}
	stop := recheckInferenceOnChange(r, provider)
	edit := make(chan error, 1)
	go func() { edit <- r.policy.Set(r.self(), inference.ActionComplete, "host:test", false) }()
	select {
	case <-entered:
	case err := <-edit:
		t.Fatalf("the edit ended before its callbacks: %v", err)
	case <-ctx.Done():
		t.Fatal("edit did not capture callbacks")
	}
	stop()
	close(release)
	select {
	case err := <-edit:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("captured callback result: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("edit did not finish")
	}
	if provider.calls.Load() != 0 {
		t.Fatal("captured callback acted after owner close")
	}
}

func TestCheckedStandingCloseJoinsBlockedDecisionAndCapturedCallback(t *testing.T) {
	for _, owner := range []string{"inference", "resource"} {
		t.Run(owner, func(t *testing.T) {
			ctx, done := testWaitContext(t, t.Context())
			defer done()
			r := testRights(t, t.TempDir())
			if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
				t.Fatal(err)
			}
			entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			pass := func(ctx context.Context) error {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				<-release
				return ctx.Err()
			}
			var stop func()
			if owner == "inference" {
				stop = recheckInferenceOnChange(r, checkedRecheckFunc(pass))
			} else {
				composed := composeResources("", router.New(), nil, nil, func(error) {})
				defer composed.close()
				composed.path = t.TempDir()
				options := leaseBookOptions(composed, router.New(), r, &standInWake{})
				options.Hold = func(context.Context, *identity.Peer, string, string) error { return nil }
				options.Standing = func(ctx context.Context, _ resourceservice.Subject, _, _ string) error { return pass(ctx) }
				book, err := resourceservice.OpenBook(options)
				if err != nil {
					t.Fatal(err)
				}
				who := resourceservice.Subject{Account: r.owner, Program: standingProgram(t, t.TempDir())}
				if got := book.Acquire(t.Context(), who, &identity.Peer{}, instrument.Card0, 1<<20, 0); got.Lease == nil {
					t.Fatal(got)
				}
				stop = recheckLeasesOnChange(r, book)
			}
			edit := make(chan error, 1)
			go func() { edit <- r.policy.Set(r.self(), inference.ActionComplete, "host:test", false) }()
			select {
			case <-entered:
			case err := <-edit:
				t.Fatalf("the edit ended before the pass: %v", err)
			case <-ctx.Done():
				t.Fatal("pass did not enter")
			}
			closed := make(chan struct{})
			go func() { stop(); close(closed) }()
			select {
			case <-cancelled:
			case <-ctx.Done():
				t.Fatal("close did not cancel")
			}
			select {
			case <-closed:
				t.Fatal("close escaped active decision")
			default:
			}
			select {
			case <-edit:
				t.Fatal("edit escaped active decision")
			default:
			}
			close(release)
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("close did not join")
			}
			select {
			case err := <-edit:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("edit: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("edit did not join")
			}
		})
	}
}

// INF-A6, RIGHTS-R23: the runtime's inference standing decides complete on
// the server and use of the credential the runtime applied, asking nobody, so
// a Block of either refuses a running operation; every committed rights change
// rechecks the provider until the hook is removed.
func TestInferenceStandingDecidesCompleteAndCredentialAgain(t *testing.T) {
	dir := t.TempDir()
	r := testRights(t, dir)
	if err := r.install([]string{inference.ActionComplete, credentials.ActionApply}, nil); err != nil {
		t.Fatal(err)
	}
	// The runtime's catalogue with the credentials receiver present, as
	// composition sets it, so use is decided as Apply decides it.
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: true})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	asked := 0
	r.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string { asked++; return "" }
	c := &runtimeCredentials{runtimeRights: r}
	program := standingProgram(t, dir)
	subject := rwire.Subject{Account: r.owner, Program: program}
	s := inference.Subject{Account: subject.Account, Program: subject.Program}
	provider := &countingRechecker{}
	unhook := recheckInferenceOnChange(r, provider)

	standing := func(credential string) string {
		t.Helper()
		refusal, err := c.standingInference(context.Background(), s, "openrouter", credential)
		if err != nil {
			t.Fatalf("standing: %v", err)
		}
		return refusal
	}
	if got := standing(""); got != "rights:not_granted" {
		t.Fatalf("with no rule the standing read %q", got)
	}
	if err := r.policy.Set(subject, inference.ActionComplete, inference.ResourceHost("openrouter"), true); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(subject, credentials.ActionApply, credentials.ResourceFor("openrouter"), true); err != nil {
		t.Fatal(err)
	}
	if got := standing("openrouter"); got != "" {
		t.Fatalf("with both rules the standing read %q", got)
	}
	if err := r.policy.Set(subject, credentials.ActionApply, credentials.ResourceFor("openrouter"), false); err != nil {
		t.Fatal(err)
	}
	if got := standing("openrouter"); got != "credential:not_permitted" {
		t.Fatalf("after the credential Block the standing read %q", got)
	}
	if got := standing(""); got != "" {
		t.Fatalf("an operation that applied no credential read %q", got)
	}
	if err := r.policy.Set(subject, inference.ActionComplete, inference.ResourceHost("openrouter"), false); err != nil {
		t.Fatal(err)
	}
	if got := standing(""); got != "rights:denied" {
		t.Fatalf("after the complete Block the standing read %q", got)
	}
	if asked != 0 {
		t.Fatalf("the standing decision asked %d questions", asked)
	}
	if n := provider.calls.Load(); n != 4 {
		t.Fatalf("four committed changes rechecked the provider %d times", n)
	}
	unhook()
	if err := r.policy.Revoke(subject, inference.ActionComplete, inference.ResourceHost("openrouter")); err != nil {
		t.Fatal(err)
	}
	if n := provider.calls.Load(); n != 4 {
		t.Fatalf("a removed hook still rechecked: %d calls", n)
	}
}

// Exercise the real checked Rights edit with a pending Start and again after
// its promotion, before the held transport can reach the loopback server.
// The server and in-memory credential backend belong to this test.
func TestCheckedRightsEditRefusesPendingInferenceStart(t *testing.T) {
	for _, fixture := range []struct{ kind, path, consumer, action string }{
		{"chat1", "/chat/completions", inference.Contract, inference.ActionComplete},
		{"chat1", "/chat/completions", inference.Contract, credentials.ActionApply},
		{"chat2", "/chat/completions", inference.Contract, inference.ActionComplete},
		{"chat3", "/chat/completions", inference.Contract, inference.ActionComplete},
		{"image", "/images/generations", inference.ImageContract, inference.ActionComplete},
		{"speech", "/audio/speech", inference.SpeechContract, inference.ActionComplete},
		{"transcription", "/audio/transcriptions", inference.TranscriptionContract, inference.ActionComplete},
		{"live", "/realtime", inference.LiveContract, inference.ActionComplete},
	} {
		t.Run(fixture.kind+"/"+fixture.action, func(t *testing.T) {
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			dir := t.TempDir()
			r := testRights(t, dir)
			if err := r.install([]string{inference.ActionComplete, credentials.ActionApply}, nil); err != nil {
				t.Fatal(err)
			}
			catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: true})
			if err != nil {
				t.Fatal(err)
			}
			r.policy.Definitions = catalog
			bound := rwire.Subject{Account: r.owner, Program: standingProgram(t, dir)}
			subject := inference.Subject{Account: bound.Account, Program: bound.Program}
			credentialSubject := cwire.Subject{Account: bound.Account, Program: bound.Program}
			const hostName, credential, model = "fixture", "fixture", "fixture-model"
			complete, use := inference.ResourceHost(hostName), credentials.ResourceFor(credential)
			if err := r.policy.Set(bound, inference.ActionComplete, complete, true); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(bound, credentials.ActionApply, use, true); err != nil {
				t.Fatal(err)
			}
			resource, refusal := complete, "rights:denied"
			if fixture.action == credentials.ActionApply {
				resource, refusal = use, "credential:not_permitted"
			}
			edit := func(permit bool) {
				t.Helper()
				snapshot, err := r.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				updated, err := r.policy.ChangeRuleContext(ctx, snapshot.Revision, bound, fixture.action, resource,
					rights.RuleEdit{Permit: &permit, By: bound}, func() error { return nil })
				if err != nil || updated.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("checked edit permit=%t: %+v %v", permit, updated, err)
				}
			}

			holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "inference-start-fixture"})
			if err != nil {
				t.Fatal(err)
			}
			const inertSecret = "inert-inference-fixture"
			registration := cwire.Registration{Name: credential, Kind: "bearer", Secret: []byte(inertSecret),
				Scope: cwire.Scope{Targets: []string{"127.0.0.1"}, Consumers: []string{fixture.consumer}}}
			if stored := holder.Store(credentialSubject, "", registration); stored.Outcome != cwire.StoreOutcomeStored {
				t.Fatal(stored.Outcome)
			}
			var sends atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/models" {
					fmt.Fprint(w, `{ "data": [{ "id": "fixture-model" }] }`)
					return
				}
				sends.Add(1)
				method := http.MethodPost
				if fixture.kind == "live" {
					method = http.MethodGet
				}
				if req.Method != method || req.URL.Path != fixture.path || req.Header.Get("Authorization") != "Bearer "+inertSecret {
					t.Error("the loopback request lost its applied fixture credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				answerCheckedStartFixture(t, w, req, fixture.kind)
			}))
			defer upstream.Close()
			wireName := router.WireOpenAICompatible
			if fixture.kind == "live" {
				wireName = router.WireOpenAIRealtime
			}
			routes := router.New(router.NewHosted(hostName, upstream.URL, wireName, credential))
			routes.UseCredentials(func(context.Context, string, string, string) (map[string]string, error) { return nil, nil })
			routes.Survey()
			standing := &runtimeCredentials{runtimeRights: r, holder: holder}
			type requestKey struct{}
			var requestChecks atomic.Int32
			type decision struct {
				refusal string
				err     error
			}
			readLast := make(chan decision, 1)
			release := make(chan struct{})
			var appliedHeaders map[string]string
			records := make(chan inference.Record, 4)
			// Hold a real request inside the supplied transport and forward it to
			// ordinary net/http even if its context changes while it waits.
			dispatch := &checkedStartTransport{path: fixture.path, next: upstream.Client().Transport,
				entered: make(chan context.Context, 1), release: make(chan struct{})}
			var releaseDispatch sync.Once
			resumeDispatch := func() { releaseDispatch.Do(func() { close(dispatch.release) }) }
			audio := gwWAV('t')
			digest := digestOf(audio)
			p, err := inference.New(inference.Config{Router: routes, Decide: r.decideInference,
				ChatLogicalOwner: "fixture-chat-history", HTTP: &http.Client{Transport: dispatch}, LiveDialer: realtime.Dial,
				ResolveContent: func(_ context.Context, s inference.Subject, want string, _ int64) ([]byte, inference.ContentOutcome) {
					if s != subject || want != digest {
						return nil, inference.ContentUnknown
					}
					return audio, inference.ContentResolved
				},
				PrepareContentWrite: func(context.Context, inference.Subject, string, string, int64) (inference.ContentCommitter, inference.ContentOutcome) {
					return func(context.Context, string, []byte) inference.ContentOutcome { return inference.ContentResolved }, inference.ContentResolved
				},
				Apply: func(ctx context.Context, _ inference.Subject, consumer, name, target string) (map[string]string, string) {
					result := holder.Apply(ctx, cwire.Use{Subject: credentialSubject, Consumer: consumer, Name: name, Target: target}, standing.decide)
					if ctx.Value(requestKey{}) != nil {
						appliedHeaders = result.Headers
					}
					return result.Headers, result.Outcome.String()
				},
				Standing: func(ctx context.Context, s inference.Subject, host, credential string) (string, error) {
					word, err := standing.standingInference(ctx, s, host, credential)
					if ctx.Value(requestKey{}) != nil && requestChecks.Add(1) == 2 {
						readLast <- decision{word, err}
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
					return word, err
				},
				Record: func(rec inference.Record) { records <- rec },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			defer resumeDispatch()
			defer recheckInferenceOnChange(r, p)()
			start := func(ctx context.Context, key string) iwire.Admission {
				return checkedStartFixture(p, ctx, subject, fixture.kind, model, credential, digest, key)
			}
			returned := make(chan iwire.Admission, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				returned <- start(context.WithValue(ctx, requestKey{}, true), "pending-key")
			}()
			defer func() {
				cancel()
				<-done
			}()
			select {
			case result := <-readLast:
				if result.err != nil || result.refusal != "" || len(appliedHeaders) == 0 {
					t.Fatalf("last check did not read an applied permit: %+v", result)
				}
			case got := <-returned:
				t.Fatalf("Start returned before its last check: %+v", got)
			case <-ctx.Done():
				t.Fatal("Start did not reach its last check", ctx.Err())
			}
			if !p.ActiveForModel(model) {
				t.Fatal("the pending Start lost its model reservation")
			}
			edit(false)
			edit(true)
			close(release)
			select {
			case got := <-returned:
				if got.Outcome != iwire.StartOutcomeNotPermitted || got.Reason != refusal || got.Operation != "" {
					t.Fatalf("pending Start after checked Block and Allow: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("pending Start did not return", ctx.Err())
			}
			if sends.Load() != 0 || len(appliedHeaders) != 0 || p.ActiveForModel(model) || requestChecks.Load() != 2 {
				t.Fatal("refused Start sent work or retained its credential or reservation, or ran an extra decision")
			}
			select {
			case rec := <-records:
				if rec.Outcome != "not_permitted" || rec.Reason != refusal || len(records) != 0 {
					t.Fatalf("refusal was not recorded once: %+v", rec)
				}
			default:
				t.Fatal("the refusal record is missing")
			}
			dispatch.hold.Store(true)
			if got := start(ctx, "pending-key"); got.Outcome != iwire.StartOutcomeAccepted || got.Operation == "" {
				t.Fatalf("Start did not promote under the saved Allow: %+v", got)
			}
			var outbound context.Context
			select {
			case outbound = <-dispatch.entered:
			case <-ctx.Done():
				t.Fatal("the promoted Start did not reach its transport", ctx.Err())
			}
			if err := outbound.Err(); err != nil {
				t.Fatalf("the held transport ended before the checked Block: %v", err)
			}
			edit(false)
			if !errors.Is(outbound.Err(), context.Canceled) {
				t.Fatal("the checked Block returned without cancelling the promoted Start")
			}
			resumeDispatch()
			select {
			case rec := <-records:
				if rec.Outcome != "cancelled" || rec.Reason != refusal || sends.Load() != 0 {
					t.Fatalf("the stopped Start ended %q (%s) with %d requests", rec.Outcome, rec.Reason, sends.Load())
				}
			case <-ctx.Done():
				t.Fatal("the cancelled Start did not finish", ctx.Err())
			}
			edit(true)
			allowed := start(ctx, "allowed-key")
			if allowed.Outcome != iwire.StartOutcomeAccepted || allowed.Operation == "" {
				t.Fatalf("new Start under the saved Allow: %+v", allowed)
			}
			if fixture.kind == "live" {
				if got := p.AppendLive(ctx, subject, allowed.Operation, 0, make([]byte, 4800)); got.Outcome != iwire.LiveInputOutcomeAccepted {
					t.Fatalf("allowed live input: %+v", got)
				}
				if got := p.CommitLive(ctx, subject, allowed.Operation); got.Outcome != iwire.LiveInputOutcomeAccepted {
					t.Fatalf("allowed live commit: %+v", got)
				}
			}
			select {
			case rec := <-records:
				if rec.Outcome != "completed" || sends.Load() != 1 {
					t.Fatalf("the allowed control ended %q (%s) with %d requests", rec.Outcome, rec.Reason, sends.Load())
				}
			case <-ctx.Done():
				t.Fatal("the allowed control did not finish", ctx.Err())
			}
		})
	}
}

type checkedStartTransport struct {
	path    string
	next    http.RoundTripper
	hold    atomic.Bool
	entered chan context.Context
	release chan struct{}
}

func (t *checkedStartTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == t.path && t.hold.Swap(false) {
		t.entered <- req.Context()
		<-t.release
	}
	return t.next.RoundTrip(req)
}

func checkedStartFixture(p *inference.Provider, ctx context.Context, s inference.Subject, kind, model, credential, digest, key string) iwire.Admission {
	guarantees := []iwire.RequestGuarantee{iwire.RequestGuaranteeHostedAllowed}
	messages := []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}}
	switch kind {
	case "chat1":
		return p.Start(ctx, s, iwire.Request{Model: model, Messages: messages, Credential: credential, Guarantees: guarantees})
	case "chat2":
		a := p.StartV2(ctx, s, iwire.RequestV2{Target: iwire.Target{Model: model},
			Content: iwire.RequestContent{Messages: messages, Credential: credential, Guarantees: guarantees}})
		return iwire.Admission{Outcome: a.Outcome, Reason: a.Reason, Operation: a.Operation}
	case "chat3":
		window := p.GetChatHistoryWindow(s).Window
		a := p.StartV3(ctx, s, iwire.RequestV3{Identity: acceptance.RequestIdentity{Key: key, HistoryEpoch: window.HistoryEpoch},
			Target: iwire.ChatTarget{Model: model}, Content: iwire.ChatContent{
				Messages:   []iwire.ChatMessage{{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: "hello"}}}},
				Credential: credential, Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeHostedAllowed},
			}})
		outcome, _ := iwire.ParseStartOutcome(a.Outcome.String())
		return iwire.Admission{Outcome: outcome, Reason: a.Reason, Operation: a.Request}
	case "image":
		return p.StartImage(ctx, s, iwire.ImageRequest{Model: model, Mode: iwire.ImageModeGenerate, Prompt: "lighthouse",
			Size: "1024x1024", Count: 1, Credential: credential, Guarantees: guarantees})
	case "speech":
		return p.StartSpeech(ctx, s, iwire.SpeechRequest{Model: model, Text: "hello", Voice: "alloy", Format: iwire.SpeechFormatWav,
			Credential: credential, Guarantees: guarantees})
	case "transcription":
		return p.StartTranscription(ctx, s, iwire.TranscriptionRequest{Model: model, AudioDigest: digest, MediaType: "audio/wav",
			Timestamps: iwire.TimestampModeNone, Credential: credential, Guarantees: guarantees})
	case "live":
		return p.StartLive(ctx, s, iwire.LiveRequest{Model: model, Voice: "marin", Format: iwire.LiveFormatPcm1624000,
			Credential: credential, Guarantees: guarantees})
	default:
		return iwire.Admission{Outcome: iwire.StartOutcomeInvalid, Reason: "fixture kind"}
	}
}

func answerCheckedStartFixture(t *testing.T, w http.ResponseWriter, req *http.Request, kind string) {
	t.Helper()
	switch kind {
	case "chat1", "chat2", "chat3":
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	case "image":
		fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(gwPNG))
	case "speech":
		w.Header().Set("Content-Type", "audio/wav")
		if _, err := w.Write(gwWAV('s')); err != nil {
			t.Error(err)
		}
	case "transcription":
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"language":"en","duration":1,"text":"hello","segments":[{"id":0,"start":0,"end":1,"text":"hello"}]}`)
	case "live":
		conn, err := websocket.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		if _, _, err := conn.Read(req.Context()); err != nil {
			t.Error(err)
			return
		}
		if err := conn.Write(req.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`)); err != nil {
			t.Error(err)
			return
		}
		for range 3 { // audio append, commit and response creation
			if _, _, err := conn.Read(req.Context()); err != nil {
				t.Error(err)
				return
			}
		}
		for _, data := range []string{
			`{"type":"response.output_audio.delta","delta":"AAA="}`,
			`{"type":"response.done","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
		} {
			if err := conn.Write(req.Context(), websocket.MessageText, []byte(data)); err != nil {
				t.Error(err)
				return
			}
		}
	}
}
