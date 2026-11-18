package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// A hosted chat start that meets a host-list refresh waits for the next host
// binding publication and then takes the ordinary decision. A host that is
// really gone or whose binding really changed still ends the call.
func TestHostedChatStartSurvivesHostListRefresh(t *testing.T) {
	const hostName, model = "refresh-host", "fixture-model"
	var posts atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && (req.URL.Path == "/models" || strings.HasSuffix(req.URL.Path, "/models")):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"` + model + `"}]}`))
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/chat/completions"):
			posts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(upstream.Close)

	p, directory, _ := registry3LegacyFixture(t)
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: hostName, Hosted: true, Kind: router.WireOpenAICompatible, Base: upstream.URL}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	routes := router.NewWithHTTPClient(upstream.Client())
	p.hostBindings = &runtimeHostBindings{rights: r, router: routes, startedView: make(chan struct{}),
		startedRights: make(chan struct{}), recovery: make(chan struct{}, 1)}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	directory.hostBindingOwner.Store(p)
	ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := &inferenceOperator{providers: p, router: routes, ceilings: ceilings, report: p.report}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := o.refreshHostsContext(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	routes.Survey()
	binding, known := p.hostBindings.currentHostBinding(hostName)
	if !known || binding == "" {
		t.Fatalf("initial fixture binding %q, known %t", binding, known)
	}
	subjectRule := rwire.Subject{Account: r.owner, Program: standingProgram(t, t.TempDir())}
	rule := rwire.PolicyRule{Subject: subjectRule, Action: inference.ActionComplete, Resource: inference.ResourceHost(hostName), Permit: true}
	if written, err := r.policy.EnsureRules(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: r.self(), Why: hostAddWhy, HostBinding: binding}, ctx.Err); err != nil || len(written) != 1 || !written[0] {
		t.Fatalf("fixture host permit: %v, %v", written, err)
	}
	subject := inference.Subject{Account: subjectRule.Account, Program: subjectRule.Program}

	rightsRecovery, stopRecovery := startInferenceRightsRecovery(r, p.hostBindings)
	t.Cleanup(stopRecovery)
	credentials := &runtimeCredentials{runtimeRights: r, hostBindings: p.hostBindings}
	o.credentials = credentials
	records := make(chan inference.Record, 1024)
	decided := make(chan struct{}, 1)
	var changedByDecision atomic.Int32
	provider, err := inference.New(inference.Config{
		Router: routes, HTTP: upstream.Client(),
		Decide: func(decideCtx context.Context, s inference.Subject, action, resource string) (string, error) {
			word, decideErr := rightsRecovery.decide(decideCtx, credentials, s, action, resource)
			switch changedByDecision.Load() {
			case 1:
				routes.SetHosts()
			case 2:
				hosts := routes.Hosts()
				if len(hosts) != 0 {
					replacement := *hosts[0]
					replacement.BindingID = "changed-binding"
					routes.SetHosts(&replacement)
				}
			}
			select {
			case decided <- struct{}{}:
			default:
			}
			return word, decideErr
		},
		Standing: func(standingCtx context.Context, s inference.Subject, host, credential string) (string, error) {
			return rightsRecovery.standing(standingCtx, credentials, s, host, credential)
		},
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "unavailable"
		},
		OnError: func(error) {},
		Record: func(rec inference.Record) {
			select {
			case records <- rec:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close() })

	var (
		gateMu   sync.Mutex
		gate     = make(chan struct{})
		second   atomic.Bool
		entered  = make(chan struct{}, 1)
		secondID = "paired:second-host"
	)
	pairedHost := &router.Host{Name: "second-host", BindingID: secondID, Hosted: true,
		Wire: router.WireOpenAICompatible, Base: "https://second.invalid"}
	paired := func() ([]*router.Host, error) {
		if second.Load() {
			return []*router.Host{pairedHost}, nil
		}
		return nil, nil
	}
	p.setPairedHostsWithContext(paired, func(readCtx context.Context) ([]*router.Host, error) {
		gateMu.Lock()
		held := gate
		gateMu.Unlock()
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-readCtx.Done():
			return nil, readCtx.Err()
		}
		return paired()
	})

	request := iwire.Request{Model: model, Messages: []iwire.Message{{Role: iwire.RoleUser,
		Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}},
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeHostedAllowed}}
	var failures []string
	const calls = 200
	for i := range calls {
		second.Store(i%2 == 0)
		nextGate := make(chan struct{})
		gateMu.Lock()
		gate = nextGate
		gateMu.Unlock()
		select {
		case <-entered:
		default:
		}
		refreshDone := make(chan error, 1)
		go func() { refreshDone <- o.refreshHostsContext(ctx, false) }()
		select {
		case <-entered:
		case <-testWait(t):
			close(nextGate)
			<-refreshDone
			t.Fatalf("call %d: refresh did not enter its host-binding window", i)
		}
		select {
		case <-decided:
		default:
		}
		callDone := make(chan iwire.Admission, 1)
		go func() { callDone <- provider.Start(ctx, subject, request) }()
		select {
		case <-decided:
		case admission := <-callDone:
			close(nextGate)
			<-refreshDone
			t.Fatalf("call %d: start returned before a decision in the refresh window: %+v", i, admission)
		case <-testWait(t):
			close(nextGate)
			<-refreshDone
			t.Fatalf("call %d: start did not reach its decision in the refresh window", i)
		}
		var modelsDone chan iwire.HostList
		if i < 50 {
			modelsDone = make(chan iwire.HostList, 1)
			go func() { modelsDone <- o.hostList(ctx, false) }()
		}
		close(nextGate)
		if modelsDone != nil {
			select {
			case list := <-modelsDone:
				if list.Outcome != iwire.ListOutcomePage || len(list.Hosts) != 1 || list.Hosts[0].Entry.Name != hostName {
					failures = append(failures, "model list during refresh: "+list.Outcome.String())
				}
			case <-testWait(t):
				failures = append(failures, "model list during refresh did not finish")
			}
		}
		select {
		case err := <-refreshDone:
			if err != nil {
				failures = append(failures, "refresh: "+err.Error())
			}
		case <-testWait(t):
			failures = append(failures, "refresh did not finish")
		}
		var admission iwire.Admission
		select {
		case admission = <-callDone:
		case <-testWait(t):
			failures = append(failures, "start did not finish after publication")
			continue
		}
		select {
		case <-decided:
		default:
		}
		if admission.Outcome != iwire.StartOutcomeAccepted || admission.Reason == "rights:unavailable" {
			failures = append(failures, admission.Outcome.String()+" "+admission.Reason)
			continue
		}
		waitRecord := testWait(t)
		for {
			select {
			case rec := <-records:
				if rec.Operation != admission.Operation {
					continue
				}
				if rec.Outcome != "completed" {
					failures = append(failures, "terminal "+rec.Outcome+" "+rec.Reason)
				}
			case <-waitRecord:
				failures = append(failures, "missing terminal record")
			}
			break
		}
	}
	if len(failures) != 0 {
		t.Fatalf("%d of %d starts failed during host-list refresh; first: %s (posts %d)", len(failures), calls, failures[0], posts.Load())
	}

	for _, test := range []struct {
		name string
		mode int32
	}{
		{"host gone", 1},
		{"host binding changed", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			changedByDecision.Store(test.mode)
			defer changedByDecision.Store(0)
			select {
			case <-decided:
			default:
			}
			startCtx, startCancel := context.WithDeadline(ctx, testWaitDeadline(t))
			defer startCancel()
			result := make(chan iwire.Admission, 1)
			go func() { result <- provider.Start(startCtx, subject, request) }()
			select {
			case admission := <-result:
				if admission.Outcome == iwire.StartOutcomeAccepted || admission.Operation != "" {
					t.Fatalf("changed host still admitted: %+v", admission)
				}
			case <-startCtx.Done():
				t.Fatal("a gone or changed host left the start waiting")
			}
		})
	}

}
