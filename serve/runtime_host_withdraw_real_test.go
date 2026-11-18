package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

type realWithdrawFixture struct {
	hostName, model   string
	posts, postsB     atomic.Int64
	p                 *runtimeProviders
	o                 *inferenceOperator
	routes            *router.Router
	provider          *inference.Provider
	r                 *runtimeRights
	ctx               context.Context
	upstream, serverB *httptest.Server
	subjectRule       rwire.Subject
	subject           inference.Subject
	request           iwire.Request
	gateMu            sync.Mutex
	gate              chan struct{}
	entered           chan struct{}
}

func newRealWithdrawFixture(t *testing.T) *realWithdrawFixture {
	t.Helper()
	f := &realWithdrawFixture{hostName: "refresh-host", model: "fixture-model", entered: make(chan struct{}, 1)}
	handler := func(posts *atomic.Int64) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models"):
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"` + f.model + `"}]}`))
			case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/chat/completions"):
				posts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			default:
				http.NotFound(w, req)
			}
		}
	}
	f.upstream = httptest.NewServer(handler(&f.posts))
	t.Cleanup(f.upstream.Close)
	f.serverB = httptest.NewServer(handler(&f.postsB))
	t.Cleanup(f.serverB.Close)
	p, _, _ := registry3LegacyFixture(t)
	f.p = p
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	f.r = r
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: f.hostName, Hosted: true, Kind: router.WireOpenAICompatible, Base: f.upstream.URL}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	f.routes = router.NewWithHTTPClient(f.upstream.Client())
	p.hostBindings = &runtimeHostBindings{rights: r, router: f.routes, startedView: make(chan struct{}), startedRights: make(chan struct{}), recovery: make(chan struct{}, 1)}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	r.policy.HostDamaged = p.hostBindings.hostDamaged
	ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.o = &inferenceOperator{providers: p, router: f.routes, ceilings: ceilings, report: p.report}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	f.ctx = ctx
	t.Cleanup(cancel)
	if err := f.o.refreshHostsContext(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	f.routes.Survey()
	binding, known := p.hostBindings.currentHostBinding(f.hostName)
	if !known || binding == "" {
		t.Fatalf("fixture binding %q %v", binding, known)
	}
	f.subjectRule = rwire.Subject{Account: r.owner, Program: standingProgram(t, t.TempDir())}
	rule := rwire.PolicyRule{Subject: f.subjectRule, Action: inference.ActionComplete, Resource: inference.ResourceHost(f.hostName), Permit: true}
	if written, err := r.policy.EnsureRules(f.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: r.self(), Why: hostAddWhy, HostBinding: binding}, f.ctx.Err); err != nil || len(written) != 1 || !written[0] {
		t.Fatalf("fixture permit %v %v", written, err)
	}
	f.subject = inference.Subject{Account: f.subjectRule.Account, Program: f.subjectRule.Program}
	rightsRecovery, stopRecovery := startInferenceRightsRecovery(r, p.hostBindings)
	t.Cleanup(stopRecovery)
	credentials := &runtimeCredentials{runtimeRights: r, hostBindings: p.hostBindings}
	f.o.credentials = credentials
	provider, err := inference.New(inference.Config{
		Router: f.routes, HTTP: f.upstream.Client(),
		AwaitHostPublication: rightsRecovery.awaitHostPublication,
		Decide: func(ctx context.Context, s inference.Subject, action, resource string) (string, error) {
			return rightsRecovery.decide(ctx, credentials, s, action, resource)
		},
		Standing: func(ctx context.Context, s inference.Subject, host, credential string) (string, error) {
			return rightsRecovery.standing(ctx, credentials, s, host, credential)
		},
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "unavailable"
		},
		OnError: func(error) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close() })
	f.provider = provider
	f.request = iwire.Request{Model: f.model, Messages: []iwire.Message{{Role: iwire.RoleUser,
		Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}},
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeHostedAllowed}}
	pairedHost := &router.Host{Name: "second-host", BindingID: "paired:second-host", Hosted: true, Wire: router.WireOpenAICompatible, Base: "https://second.invalid"}
	paired := func() ([]*router.Host, error) { return []*router.Host{pairedHost}, nil }
	p.setPairedHostsWithContext(paired, func(readCtx context.Context) ([]*router.Host, error) {
		f.gateMu.Lock()
		held := f.gate
		f.gateMu.Unlock()
		select {
		case f.entered <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-readCtx.Done():
			return nil, readCtx.Err()
		}
		return paired()
	})
	return f
}

// withdrawAttemptWindow lets the 20 concurrent starts reach provider.Start before
// the test reads the refused count; measured at 200ms with a 50ms margin under load.
const withdrawAttemptWindow = 200 * time.Millisecond

func (f *realWithdrawFixture) reachesA(t *testing.T) {
	t.Helper()
	before := f.posts.Load()
	admission := f.provider.Start(f.ctx, f.subject, f.request)
	if admission.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("pre-change call did not start: %+v", admission)
	}
	deadline := testWaitDeadline(t)
	for f.posts.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("pre-change call did not reach server A")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *realWithdrawFixture) heldChange(t *testing.T, change func()) {
	t.Helper()
	f.reachesA(t)
	before := f.posts.Load()
	change()
	nextGate := make(chan struct{})
	f.gateMu.Lock()
	f.gate = nextGate
	f.gateMu.Unlock()
	select {
	case <-f.entered:
	default:
	}
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- f.o.refreshHostsContext(f.ctx, false) }()
	select {
	case <-f.entered:
	case <-testWait(t):
		close(nextGate)
		<-refreshDone
		t.Fatal("refresh did not enter its window")
	}
	var starts sync.WaitGroup
	for i := 0; i < 20; i++ {
		starts.Add(1)
		go func() {
			defer starts.Done()
			startCtx, cancel := context.WithDeadline(f.ctx, testWaitDeadline(t))
			defer cancel()
			_ = f.provider.Start(startCtx, f.subject, f.request)
		}()
	}
	time.Sleep(withdrawAttemptWindow)
	if got := f.posts.Load() - before; got != 0 {
		close(nextGate)
		starts.Wait()
		<-refreshDone
		t.Fatalf("old server A reached %d times during held refresh", got)
	}
	close(nextGate)
	starts.Wait()
	select {
	case err := <-refreshDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-testWait(t):
		t.Fatal("refresh did not finish")
	}
	if got := f.posts.Load() - before; got != 0 {
		t.Fatalf("old server A reached %d times after refresh", got)
	}
}

func TestRealHostWithdrawal(t *testing.T) {
	cases := []struct {
		name   string
		change func(f *realWithdrawFixture, t *testing.T)
	}{
		{"server B", func(f *realWithdrawFixture, t *testing.T) {
			e := iwire.HostEntry{Name: f.hostName, Hosted: true, Kind: router.WireOpenAICompatible, Base: f.serverB.URL}
			registry3WriteLegacy(t, f.p.installation, newHostFile(e, declaredByOperator))
		}},
		{"another key", func(f *realWithdrawFixture, t *testing.T) {
			e := iwire.HostEntry{Name: f.hostName, Hosted: true, Kind: router.WireOpenAICompatible, Base: f.upstream.URL, Credential: "key-b"}
			registry3WriteLegacy(t, f.p.installation, newHostFile(e, declaredByOperator))
		}},
		{"another engine", func(f *realWithdrawFixture, t *testing.T) {
			e := iwire.HostEntry{Name: f.hostName, Hosted: true, Kind: router.WireAnthropicMessages, Base: f.upstream.URL}
			registry3WriteLegacy(t, f.p.installation, newHostFile(e, declaredByOperator))
		}},
		{"declaration removed", func(f *realWithdrawFixture, t *testing.T) {
			if err := os.Remove(filepath.Join(f.p.installation, f.hostName+".json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"permission taken back", func(f *realWithdrawFixture, t *testing.T) {
			read := f.r.policy.ReadRule(f.subjectRule, inference.ActionComplete, inference.ResourceHost(f.hostName))
			if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil {
				t.Fatalf("read rule: %+v", read)
			}
			removed, err := f.r.policy.ChangeRuleContext(f.ctx, read.Revision, f.subjectRule, inference.ActionComplete, inference.ResourceHost(f.hostName), rights.RuleEdit{By: f.r.self(), Exact: true}, f.ctx.Err)
			if err != nil || removed.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("remove rule: %+v %v", removed, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRealWithdrawFixture(t)
			f.heldChange(t, func() { tc.change(f, t) })
		})
	}
}
