package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestDamagedDeclarationIsLeftOutAndGoodHostsAnswer(t *testing.T) {
	f := newRealWithdrawFixture(t)
	var reports []error
	f.p.report = func(err error) { reports = append(reports, err) }
	var postsB atomic.Int64
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"second-model"}]}`))
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/chat/completions"):
			postsB.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, req)
		}
	}))
	defer second.Close()
	const secondHost = "good-b"
	entry := iwire.HostEntry{Name: secondHost, Hosted: true, Kind: router.WireOpenAICompatible, Base: second.URL}
	registry3WriteLegacy(t, f.p.installation, newHostFile(entry, declaredByOperator))
	damaged := filepath.Join(f.p.installation, "broken-host.json")
	if err := os.WriteFile(damaged, []byte(`{"version":2,"declaration":{"name":"broken-host",`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.gateMu.Lock()
	f.gate = make(chan struct{})
	close(f.gate)
	f.gateMu.Unlock()
	if err := f.o.refreshHostsContext(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := f.p.reconcileHostBindings(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	f.routes.Survey()
	bindingB, known := f.p.hostBindings.currentHostBinding(secondHost)
	if !known || bindingB == "" {
		t.Fatalf("second good host has no binding: %q %t", bindingB, known)
	}
	rule := rwire.PolicyRule{Subject: f.subjectRule, Action: inference.ActionComplete, Resource: inference.ResourceHost(secondHost), Permit: true}
	if written, err := f.r.policy.EnsureRules(f.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.r.self(), Why: hostAddWhy, HostBinding: bindingB}, f.ctx.Err); err != nil || len(written) != 1 || !written[0] {
		t.Fatalf("second host permit %v %v", written, err)
	}
	f.reachesA(t)
	before := postsB.Load()
	request := f.request
	request.Model = "second-model"
	if admission := f.provider.Start(f.ctx, f.subject, request); admission.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("second good host did not accept: %+v", admission)
	}
	deadline := testWaitDeadline(t)
	for postsB.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("second good host did not answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	found := 0
	for _, err := range reports {
		if strings.Contains(err.Error(), "broken-host.json") {
			found++
			if !strings.Contains(err.Error(), "damaged") {
				t.Fatalf("damaged declaration line lacks reason: %v", err)
			}
		}
	}
	if found == 0 {
		t.Fatalf("no damaged declaration log line: %v", reports)
	}
	reports = nil
	if files := f.p.hostFiles(); len(files) != 2 {
		t.Fatalf("hosts listed with one damaged entry: %d", len(files))
	}
	found = 0
	for _, err := range reports {
		if strings.Contains(err.Error(), "broken-host.json") {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("one read logged damaged declaration %d times: %v", found, reports)
	}
	if binding, _ := f.p.hostBindings.currentHostBinding("broken-host"); binding != "" {
		t.Fatal("damaged declaration stayed bound")
	}
	secondFile := filepath.Join(f.p.installation, secondHost+".json")
	original, err := os.ReadFile(secondFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondFile, []byte(`{"version":2,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.o.refreshHostsContext(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := f.p.reconcileHostBindings(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	if binding, _ := f.p.hostBindings.currentHostBinding(secondHost); binding != "" {
		t.Fatalf("newly damaged host kept its older binding %q", binding)
	}
	if admission := f.provider.Start(f.ctx, f.subject, request); admission.Outcome == iwire.StartOutcomeAccepted {
		t.Fatal("newly damaged host still accepted a call")
	}
	if got := f.r.policy.ReadRule(f.subjectRule, inference.ActionComplete, inference.ResourceHost(secondHost)); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("damaging the host retired its permission: %+v", got)
	}
	if err := os.WriteFile(secondFile, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.o.refreshHostsContext(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := f.p.reconcileHostBindings(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	f.routes.Survey()
	if binding, known := f.p.hostBindings.currentHostBinding(secondHost); !known || binding != bindingB {
		t.Fatalf("repaired host binding %q, known %t, want %q", binding, known, bindingB)
	}
	if got := f.r.policy.Decide(f.subjectRule, inference.ActionComplete, inference.ResourceHost(secondHost)); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("repair lost the saved permission: %+v", got)
	}
	before = postsB.Load()
	if admission := f.provider.Start(f.ctx, f.subject, request); admission.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("repaired host did not accept: %+v", admission)
	}
	deadline = testWaitDeadline(t)
	for postsB.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("repaired host did not answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnreadableHostAdoptionRecordAsksAgainAndKeepsHostsWorking(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(r.self(), inference.ActionComplete, inference.ResourceHost("kept"), true); err != nil {
		t.Fatal(err)
	}
	path := r.path + ".host-adoption-hold"
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var reports []error
	current := map[string]string{"kept": "binding"}
	if err := r.adoptCheckedHosts(ctx, current, false, func(err error) { reports = append(reports, err) }); err != nil {
		t.Fatalf("an unreadable record stopped every host: %v", err)
	}
	if len(current) != 0 {
		t.Fatalf("an unreadable record proved a server: %v", current)
	}
	if len(reports) == 0 || !strings.Contains(reports[0].Error(), path) {
		t.Fatalf("no log line names the unreadable record: %v", reports)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the unreadable record stayed: %v", err)
	}
	// A converted profile never reads the record again.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, damaged := range []bool{false, true} {
		if err := r.adoptCheckedHosts(ctx, map[string]string{"kept": "binding"}, damaged, func(err error) { t.Error(err) }); err != nil {
			t.Fatalf("a converted profile failed on the record (damaged %t): %v", damaged, err)
		}
	}
}
