package main

import (
	"context"
	"encoding/json"
	"fmt"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// A registry refresh overtakes the first useful model listing after restart.
// The old generation's HTTP 200 cannot populate the new host generation.
func TestGatewayColdHostPublication(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("requires native loopback program proof")
	}
	fixture := newGwChatFixture(t)
	var routes atomic.Pointer[router.Router]
	var interrupted atomic.Bool
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			r := routes.Load()
			if r == nil {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			if interrupted.CompareAndSwap(false, true) {
				r.SetHosts(r.Hosts()...)
			}
		} else {
			posts.Add(1)
		}
		fixture.server.Config.Handler.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	options, _ := isolatedRuntime(t)
	options.gateway = freeLoopbackPort(t)
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile), fmt.Sprintf(`{"local":[],"hosted":[{"name":"gwhost","base":%q,"wire":"openai-compatible","credential":"gw-cred","profiles":["chat"]}]}`, server.URL))
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stop := startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	out, diag, err := runCredentialsWithRuntimeProof(t, gwFixtureSecret+"\n", append([]string{"add", "gw-cred", "--target", "127.0.0.1", "--for", inference.Contract, "--for", "abstraction.router/router@1", "--from-stdin", "--use-by", self}, endpoint...)...)
	requireUserScopeAdd(t, err, out+diag)
	gwGrantWindowClient(t, options, self, "gw-cred")
	gwGrant(t, options, self, inference.ActionComplete, inference.ResourceHost("gwhost"))
	out, err = runInference(t, append([]string{"key", "issue", "--for", self, "--credential", "gw-cred", "--json"}, endpoint...)...)
	var issued struct{ Key string }
	if err != nil || json.Unmarshal([]byte(out), &issued) != nil || issued.Key == "" {
		t.Fatal("issue key", err)
	}
	stop()

	var directory *applicationDirectory
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(state string, h *applicationsHost) {
		if state == options.stateDir {
			directory = h.directory
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	startInferenceRuntime(t, options)
	r := directory.hostBindingOwner.Load().hostBindings.router
	routes.Store(r)
	r.SetHosts(r.Hosts()...)
	status, body := ollamaCall(t, http.MethodPost, options.gateway, "/v1/chat/completions", `{"model":"gw-chat-model","stream":false,"messages":[{"role":"user","content":"hi"}]}`, map[string]string{"Authorization": "Bearer " + issued.Key, "Content-Type": "application/json"})
	if !interrupted.Load() || status != http.StatusOK || posts.Load() != 1 {
		t.Fatalf("interrupted=%v posts=%d status=%d body=%s", interrupted.Load(), posts.Load(), status, body)
	}
}

func TestHostBindingDemandAfterPublication(t *testing.T) {
	f := newRealWithdrawFixture(t)
	f.p.setPairedHostsWithContext(nil, nil)
	b := f.p.hostBindings
	ctx, cancel := context.WithCancel(f.ctx)
	entered, resume := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	f.routes.SetHeldDemand(func() {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.recover(ctx, func(ctx context.Context) {
			if err := f.o.refreshHostsContext(ctx, true); err != nil && ctx.Err() == nil {
				t.Errorf("refresh: %v", err)
			}
		})
	}()
	defer func() { cancel(); <-done }()
	f.p.invalidateHostBindings()
	b.requestRecovery()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if binding, known := b.currentHostBinding(f.hostName); !known || binding == "" {
		t.Fatal("first recovery did not publish before surveying")
	}

	// A second reread withdraws the host and loses its caller at reconciliation.
	read, stop := context.WithCancel(ctx)
	finish := f.p.beginHostBindingEdit(read, "second reread")
	b.withdrawChangedHostBindings(nil)
	stop()
	finish()
	if current := b.current.Load(); !current.held || current.pending != 0 || b.retrying.Load() {
		t.Fatal("expected a held view without a writer or retry")
	}
	changed := b.hostBindingChanged()
	b.requestRecovery()
	if len(b.recovery) != 1 {
		t.Fatal("demand after publication was lost during the survey")
	}
	close(resume)
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if binding, known := b.currentHostBinding(f.hostName); !known || binding == "" || b.current.Load().held {
		t.Fatal("successor did not publish the complete view")
	}
}

// An unlisted model while the registry is held has no definitive negative
// answer. A waiting call wakes the same recovery owner even at cold start.
func TestFailedRegistryWaitsForHostPublication(t *testing.T) {
	for _, mode := range []string{"cold", "held", "cancel", "edit", "reread"} {
		t.Run(mode, func(t *testing.T) {
			f := newRealWithdrawFixture(t)
			b := f.p.hostBindings
			req := f.request
			hosts := f.routes.Hosts()
			var finish func()
			switch mode {
			case "held", "cancel":
				f.failRegistry(t)
				req.Model = "unlisted-model-42"
			case "cold":
				b.current.Store(nil)
				f.routes.SetHosts()
			case "reread":
				// The model host's own declaration changed between Connect and
				// the first chat: a running reread has taken it off the view
				// the runtime still serves, and its permit stays saved.
				finish = f.p.beginHostBindingEdit(f.ctx, "test")
				b.withdrawChangedHostBindings(nil)
			case "edit":
				_, finish = f.p.beginHostAuthorityEdit(f.ctx, f.hostName)
				if finish == nil {
					t.Fatal("edit refused")
				}
				f.routes.SetHosts()
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			done := make(chan iwire.Admission, 1)
			go func() { done <- f.provider.Start(ctx, f.subject, req) }()
			select {
			case got := <-done:
				t.Fatalf("answered before publication: %+v", got)
			case <-b.recovery:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "cancel" {
				cancel()
			} else {
				if finish != nil {
					f.routes.SetHosts(hosts...)
					finish()
				} else {
					f.p.setPairedHostsWithContext(nil, nil)
					if err := f.o.refreshHostsContext(ctx, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			select {
			case got := <-done:
				want := iwire.StartOutcomeAccepted
				if mode == "held" {
					want = iwire.StartOutcomeNoHost
				}
				if mode == "cancel" {
					want = iwire.StartOutcomeUnavailable
				}
				if got.Outcome != want {
					t.Fatalf("want %v, got %+v", want, got)
				}
			case <-f.ctx.Done():
				t.Fatal("publication did not release call")
			}
		})
	}
}
