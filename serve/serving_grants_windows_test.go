package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstraction-model/go/releasefiles"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstraction-router/go"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The second process of the runtime's image in these tests: it dials an
// endpoint so the test can bind it, or probes a running runtime's services.
const (
	servingGrantsDialEnv  = "OA_TEST_SERVING_GRANTS_DIAL"
	servingGrantsProbeEnv = "OA_TEST_SERVING_GRANTS_PROBE"
	servingGrantsChoice   = "serving-grants-runtime-choice"
)

// servingGrantsProbe is what one process read through each service.
type servingGrantsProbe struct {
	Jobs    string
	Storage string
	Audit   string
	// Observe and Withdraw are the runtime's own notification, observed and
	// withdrawn by its key.
	Observe  string
	Withdraw string
	// Answer is the operator answer to the runtime's choice; ChoiceID names
	// it.
	Answer string
}

// TestServingGrantsSecondProcess is the second process of the runtime's
// image. It does nothing in a normal run.
func TestServingGrantsSecondProcess(t *testing.T) {
	if endpoint := os.Getenv(servingGrantsDialEnv); endpoint != "" {
		conn, err := listen.Dial(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := listen.WriteFrameTo(conn, []byte("{}"), 1<<10); err != nil {
			t.Fatal(err)
		}
		//unchecked: the reply or the close both end the binding
		_, _ = io.ReadAll(conn)
		return
	}
	args := os.Getenv(servingGrantsProbeEnv)
	if args == "" {
		t.Skip("runs as the second process of the runtime's image")
	}
	var probe struct {
		Endpoint, Choice string
		Replay           int64
	}
	if err := json.Unmarshal([]byte(args), &probe); err != nil {
		t.Fatal(err)
	}
	out := probeServingGrants(t, runtimeFlags{endpoint: probe.Endpoint}, probe.Choice, probe.Replay)
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("SERVING-GRANTS %s\n", encoded)
}

// probeServingGrants reads each service the runtime's installation rules
// gate, observes the runtime's own choice by key and answers it.
func probeServingGrants(t *testing.T, options runtimeFlags, choice string, replay int64) servingGrantsProbe {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	outcome := func(value fmt.Stringer, err error) string {
		if err != nil {
			return "error: " + err.Error()
		}
		return value.String()
	}
	var out servingGrantsProbe
	if operator, err := machine.ResolveJobOperator(ctx, local); err != nil {
		out.Jobs = "unresolved: " + err.Error()
	} else {
		page, err := operator.ListAccountWork(ctx, "", 16)
		out.Jobs = outcome(page.Outcome, err)
	}
	if inventory, err := machine.ResolveStorageInventory(ctx, local); err != nil {
		out.Storage = "unresolved: " + err.Error()
	} else {
		page, err := inventory.List(ctx, "", 16)
		out.Storage = outcome(page.Outcome, err)
	}
	if operator, err := machine.ResolveInferenceOperator(ctx, local); err != nil {
		out.Audit = "unresolved: " + err.Error()
	} else {
		page, err := operator.Audit(ctx, 0, 16)
		out.Audit = outcome(page.Outcome, err)
	}
	if notices, err := machine.ResolveAsksNotification(ctx, local); err != nil {
		out.Observe = "unresolved: " + err.Error()
	} else {
		ref := askswire.RequestRef{Key: servingGrantsChoice, ReplayUntilMs: replay}
		observed, err := notices.ObserveContext(ctx, ref, 0)
		out.Observe = outcome(observed.Outcome, err)
		withdrawn, err := notices.WithdrawContext(ctx, ref)
		out.Withdraw = outcome(withdrawn.Outcome, err)
	}
	if choice != "" {
		if operator, err := machine.ResolveAsksOperator(ctx, local); err != nil {
			out.Answer = "unresolved: " + err.Error()
		} else {
			decision, err := operator.AnswerChoiceContext(ctx, choice, "keep")
			out.Answer = outcome(decision.Outcome, err)
		}
	}
	return out
}

// A second process started from the runtime's own image is an ordinary
// program for every grant the runtime holds beyond operator administration
// (architect ruling 2026-11-27, runtime image is not the runtime). This test
// process is the serving runtime. Under the installed rules the second
// process reads every program's jobs, storage inventory and the inference
// audit as refused. It neither finds nor withdraws the runtime's own
// notification by its key, and its operator answer to a pending choice is
// forbidden. The serving runtime keeps each read over its own connection,
// its notification stays posted, and the choice stays pending.
func TestRuntimeImageReachesNoServingGrantOverIPC(t *testing.T) {
	var composed *runtimeRights
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		// Only the person's own windows answer here, as installed.
		o.composedRights = func(r *runtimeRights) { r.operatorDirect, composed = nil, r }
	})
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	if composed == nil || composed.changes == nil || composed.changes.asks == nil {
		t.Fatal("the runtime composed no Asks owner")
	}
	runtimeAsks := composed.changes.asks
	now := time.Now()
	replay := now.Add(time.Hour).UnixMilli()
	ref := askswire.RequestRef{Key: servingGrantsChoice, ReplayUntilMs: replay}
	notice := askswire.NotificationRequest{RequestRef: ref, Title: "Waiting for an answer", Body: "fixture", Delivery: askswire.NotificationDeliveryNow,
		ExpiresMs: now.Add(30 * time.Minute).UnixMilli(), Actions: []askswire.NotificationAction{}}
	posted, _, err := runtimeAsks.book.PostNotificationFrom(runtimeAsks.scope, composed.self().Program, notice, listen.Seen{Why: "serving grants test"}, asks.Publisher{}, func() error { return nil })
	if err != nil || posted.Outcome != askswire.NotificationOutcomePosted {
		t.Fatalf("the runtime's own notification: %+v %v", posted, err)
	}
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	choices, err := machine.ResolveAsksApplicationV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := choices.AskContext(ctx, askswire.ChoiceRequest{RequestRef: askswire.RequestRef{Key: servingGrantsChoice, ReplayUntilMs: replay},
		Title: "The output already exists", Options: []askswire.ChoiceOption{{ID: "replace", Label: "Replace"}, {ID: "keep", Label: "Keep"}},
		PendingUntilMs: now.Add(10 * time.Minute).UnixMilli()})
	if err != nil || asked.Outcome.String() != "pending" || asked.ID == "" {
		t.Fatalf("the choice: %+v %v", asked, err)
	}

	serving := probeServingGrants(t, options, "", 0)
	for path, read := range map[string]string{"jobs": serving.Jobs, "storage": serving.Storage, "audit": serving.Audit} {
		if read != "page" {
			t.Errorf("the serving runtime's %s read %q", path, read)
		}
	}

	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(struct {
		Endpoint, Choice string
		Replay           int64
	}{options.endpoint, asked.ID, replay})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, program, "-test.run=^TestServingGrantsSecondProcess$", "-test.v")
	cmd.Env = append(os.Environ(), servingGrantsProbeEnv+"="+string(args))
	printed, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the second process: %v\n%s", err, printed)
	}
	_, line, ok := strings.Cut(string(printed), "SERVING-GRANTS ")
	if !ok {
		t.Fatalf("the second process reported nothing:\n%s", printed)
	}
	line, _, _ = strings.Cut(line, "\n")
	var second servingGrantsProbe
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &second); err != nil {
		t.Fatalf("%v: %s", err, line)
	}
	for path, read := range map[string]string{"jobs": second.Jobs, "storage": second.Storage, "audit": second.Audit} {
		if read == "page" || read == "ok" || strings.HasPrefix(read, "unresolved") {
			t.Errorf("the second process's %s read %q", path, read)
		}
	}
	if second.Observe != "unknown" || second.Withdraw != "unknown" {
		t.Errorf("the second process reached the runtime's own notification: observe %q, withdraw %q", second.Observe, second.Withdraw)
	}
	if second.Answer != "forbidden" {
		t.Errorf("the second process answered the choice: %q", second.Answer)
	}
	if observed, err := runtimeAsks.book.ObserveNotification(runtimeAsks.scope, ref); err != nil || observed.Outcome != askswire.NotificationOutcomePosted {
		t.Errorf("the runtime's notification after the second process: %+v %v", observed, err)
	}
	if observed, err := choices.ObserveContext(ctx, ref, 0); err != nil || observed.Outcome.String() != "pending" {
		t.Errorf("the choice after the second process: %+v %v", observed, err)
	}
}

// runtimeImagePeer binds a live process: this process when program is "",
// otherwise a process started from program, a copy of this test's image or
// the image itself.
func runtimeImagePeer(t *testing.T, program string) *identity.Peer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	endpoint := shortMediationEndpoint(t)
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	bound := make(chan *identity.Peer, 1)
	failed := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			failed <- err
			return
		}
		defer conn.Close()
		call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<10)
		if err != nil {
			failed <- err
			return
		}
		defer call.Close()
		peer, err := call.Peer()
		if err != nil {
			failed <- err
			return
		}
		bound <- peer
	}()
	if program != "" {
		cmd := exec.CommandContext(ctx, program, "-test.run=^TestServingGrantsSecondProcess$")
		cmd.Env = append(os.Environ(), servingGrantsDialEnv+"="+endpoint)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer cmd.Wait()
	} else {
		conn, err := listen.Dial(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := listen.WriteFrameTo(conn, []byte("{}"), 1<<10); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case peer := <-bound:
		return peer
	case err := <-failed:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("no process bound")
	}
	return nil
}

// Every rule the runtime wrote for its own program holds, for a second
// process of its image, only for operator administration (architect ruling
// 2026-11-27). Under the installed rules and the rules adding a paid hosted
// server writes, that process reads not_granted for job submit, cancel and
// inventory, the download operator, storage inventory and release model
// content, the resource table and its holds, the inference audit, whole log
// history, hosted inference on the paid server and its credential. The paid
// server's not_granted asks the person through the first-use question, and
// a rule the person gives admits the process. Settings, the credential
// holder's administration, the model catalogue and the router stay its
// own. The serving runtime keeps every grant.
func TestRuntimeImageHoldsOnlyOperatorAdministration(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	// The console runtime image beside this one, as installed.
	twin := copyTestBinaryTo(t, filepath.Dir(mustExecutable(t)), "openabstractions")
	t.Cleanup(func() { os.Remove(twin) })
	r := testRights(t, t.TempDir())
	r.operators = append(r.operators, twin)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	held, administration, paid := installServingRules(t, r)
	var asked []string
	r.firstUse = func(_ context.Context, subject rwire.Subject, _ func() asks.Publisher, action, resource string) string {
		asked = append(asked, action+" "+resource)
		return "question"
	}

	decide := func(peer *identity.Peer, rule installationRule) string {
		err := r.Require(ctx, peer, rule.Action, rule.Resource)
		var refused *enforce.DecisionError
		switch {
		case err == nil:
			return "permitted"
		case errors.As(err, &refused):
			return refused.Outcome
		}
		return err.Error()
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	servingPeer, second, twinPeer := runtimeImagePeer(t, ""), runtimeImagePeer(t, exe), runtimeImagePeer(t, twin)
	for _, rule := range append(append([]installationRule{}, held...), administration...) {
		if got := decide(servingPeer, rule); got != "permitted" {
			t.Errorf("the serving runtime's %s on %s: %s", rule.Action, rule.Resource, got)
		}
	}
	asked = nil
	for _, rule := range held {
		for name, peer := range map[string]*identity.Peer{"second process": second, "windowless twin": twinPeer} {
			if got := decide(peer, rule); got != "not_granted" {
				t.Errorf("the %s's %s on %s: %s", name, rule.Action, rule.Resource, got)
			}
		}
	}

	// The production policies that decide without a bound peer: the
	// reader@1 and observer@1 whole-history policy and the storage reader.
	var logOptions host.Options
	gateByRights(&logOptions, r.decider())
	if err := composeServingLog(&logOptions, func(err error) { t.Fatal(err) }); err != nil {
		t.Fatal(err)
	}
	content := &runtimeContent{rights: r, provenance: t.TempDir()}
	var storageOptions host.Options
	content.configure(&storageOptions)
	release := "sha256:" + releasefiles.ModelDigests()[0]
	for name, peer := range map[string]*identity.Peer{"serving runtime": servingPeer, "second process": second, "windowless twin": twinPeer} {
		history := logOptions.LogHistoryPolicy(ctx, peer)
		read := storageOptions.StoragePolicy(ctx, peer, release)
		if serving := name == "serving runtime"; serving != (history == nil) || serving != (read == nil) {
			t.Errorf("the %s's whole history: %v; release model read: %v", name, history, read)
		}
	}
	if !slicesContainsString(asked, inference.ActionComplete+" "+inference.ResourceHost(paid.Name)) {
		t.Errorf("the paid server's not_granted asked nothing: %q", asked)
	}
	for _, rule := range administration {
		if got := decide(second, rule); got != "permitted" {
			t.Errorf("the second process's administration %s on %s: %s", rule.Action, rule.Resource, got)
		}
	}

	// The person allows the second process's own job inventory.
	subject := r.self()
	read := r.policy.ReadRule(subject, host.JobInventoryAction, host.JobResource)
	allow := true
	if edit, err := r.policy.ChangeRule(read.Revision, subject, host.JobInventoryAction, host.JobResource,
		rights.RuleEdit{Permit: &allow, By: rwire.Subject{Account: r.owner, Program: r.operators[1]}, Why: "allowed typed permission", Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's rule: %+v %v", edit, err)
	}
	if got := decide(second, installationRule{host.JobInventoryAction, host.JobResource}); got != "permitted" {
		t.Errorf("the person's rule did not admit the second process: %s; rule %+v", got, r.policy.ReadRule(subject, host.JobInventoryAction, host.JobResource).Record)
	}
}

// installServingRules writes the installed rules and the rules adding a paid
// hosted server writes into r, and splits them: the rules held for the
// serving runtime, and operator administration.
func installServingRules(t *testing.T, r *runtimeRights) (held, administration []installationRule, paid iwire.HostEntry) {
	t.Helper()
	permit := storageservice.Policy(func(context.Context, *identity.Peer, string) error { return nil })
	o := host.Options{JobRoot: t.TempDir(), JobExecutor: composedDownloadExecutor(t), Router: &router.Router{},
		ResourceTable: &resourceservice.Table{}, ResourceLeases: &resourceservice.Book{}, StorageInventoryPolicy: permit,
		Credentials: struct{ host.CredentialsService }{}, Inference: struct{ host.InferenceService }{},
		Registry: struct{ host.RegistryService }{}, Applications: struct{ host.ApplicationsService }{}}
	rules := installationRules(o, []string{"registry:test"})
	actions := runtimeComposedActions(o)
	for _, rule := range rules {
		actions = append(actions, rule.Action)
	}
	actions = append(actions, inference.ActionComplete, credentials.ActionApply)
	if err := r.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	// The Panel adds a paid hosted server: its rules name every operator
	// program, the runtime's included.
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Error(err) }}
	bindFixtureHostRights(t, p, r)
	operator := &inferenceOperator{providers: p, credentials: &runtimeCredentials{runtimeRights: r}}
	panel := inference.Subject{Account: r.owner, Program: r.operators[1]}
	paid = iwire.HostEntry{Name: "paid", Hosted: true, Credential: "paid-key", Base: "https://fixture.invalid", Kind: router.WireOpenAICompatible}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	change, binding := p.declareAdmitted(t.Context(), revision, newHostFile(paid, declaredByOperator), nil, false)
	if change.Outcome != wire.DeclarationEditOutcomeApplied || binding == "" {
		t.Fatalf("fixture paid host: %+v", change)
	}
	if err := operator.writeDeclaredRules(t.Context(), operator.hostRuleList(panel, paid), false, binding); err != nil {
		t.Fatal(err)
	}
	held = []installationRule{
		{inference.ActionComplete, inference.ResourceHost(paid.Name)},
		{credentials.ActionApply, credentials.ResourceFor(paid.Credential)},
	}
	for _, rule := range rules {
		if rule.Action == host.DownloadPartialDeleteAction {
			// Only the Panel window holds it.
			continue
		}
		if operatorAdministration(rule.Action) {
			administration = append(administration, rule)
		} else {
			held = append(held, rule)
		}
	}
	for _, want := range []string{host.JobInventoryAction, host.JobSubmitAction, host.JobCancelAction, host.DownloadOperatorReadAction,
		inventoryReadAction, contentReadAction, host.ResourceTableReadAction, resourceservice.ActionHold, inference.ActionAuditRead, host.LogHistoryAction} {
		if !slicesContainsAction(held, want) {
			t.Fatalf("the installed rules name no %s", want)
		}
	}
	if !slicesContainsAction(administration, host.ConfigEditAction) || !slicesContainsAction(administration, routerservice.ActionInventory) {
		t.Fatalf("the installed rules name no administration: %+v", administration)
	}
	return held, administration, paid
}

// A decision for a runtime image that names no live process, or names one
// that binds another program, fails closed (ruling 2026-11-27, "Serving
// grants"). Under the installed rules and the paid host's rules, every rule
// the runtime wrote beyond operator administration reads not_granted
// through the in-process decision, the legacy operation check, the job
// standing and the lease standing. The serving
// runtime's own decisions, marked in process, keep every grant, and the
// mark restores nothing for the windowless twin; operator administration
// stands either way.
func TestUnboundRuntimeImageDecisionFailsClosed(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	// The console runtime image beside this one, as installed.
	twin := copyTestBinaryTo(t, filepath.Dir(mustExecutable(t)), "openabstractions")
	t.Cleanup(func() { os.Remove(twin) })
	r := testRights(t, t.TempDir())
	r.operators = append(r.operators, twin)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	held, administration, _ := installServingRules(t, r)
	r.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string { return "" }
	other := copyTestBinaryTo(t, t.TempDir(), "another-app")
	t.Cleanup(func() { os.Remove(other) })
	otherPeer := runtimeImagePeer(t, other)
	self := r.self()
	for _, rule := range held {
		for name, decisionCtx := range map[string]context.Context{"no peer": ctx, "another program's peer": rights.WithBoundPeer(ctx, otherPeer)} {
			if got := r.decide(decisionCtx, self, rule.Action, rule.Resource).Outcome; got != rwire.DecisionOutcomeNotGranted {
				t.Errorf("%s: %s on %s: %s", name, rule.Action, rule.Resource, got)
			}
			legacy := rwire.LegacyOperationRequest{LegacyAction: rule.Action, LegacyResource: rule.Resource}
			if got := r.CheckLegacyOperationContext(decisionCtx, self, legacy).Outcome; got != rwire.DecisionOutcomeNotGranted {
				t.Errorf("%s: legacy %s on %s: %s", name, rule.Action, rule.Resource, got)
			}
		}
		if got := r.decide(asServing(ctx), self, rule.Action, rule.Resource).Outcome; got != rwire.DecisionOutcomePermitted {
			t.Errorf("the serving runtime's own %s on %s: %s", rule.Action, rule.Resource, got)
		}
		if got := r.decideOwn(ctx, rule.Action, rule.Resource).Outcome; got != rwire.DecisionOutcomePermitted {
			t.Errorf("decideOwn %s on %s: %s", rule.Action, rule.Resource, got)
		}
		// The mark is about the runtime's own image; the twin's rule stands
		// only for the serving process.
		twinSubject := rwire.Subject{Account: r.owner, Program: twin}
		if r.policy.ReadRule(twinSubject, rule.Action, rule.Resource).Outcome == rwire.RuleReadOutcomeFound {
			if got := r.decide(asServing(ctx), twinSubject, rule.Action, rule.Resource).Outcome; got != rwire.DecisionOutcomeNotGranted {
				t.Errorf("a marked decision for the twin's %s on %s: %s", rule.Action, rule.Resource, got)
			}
		}
	}
	for _, rule := range administration {
		if got := r.decide(ctx, self, rule.Action, rule.Resource).Outcome; got != rwire.DecisionOutcomePermitted {
			t.Errorf("administration %s on %s without a peer: %s", rule.Action, rule.Resource, got)
		}
	}

	// The job standing and the lease standing decide for a subject without
	// a process.
	standing := host.JobStandingFromRights(r.jobSubjectDecision)
	if why, err := standing(ctx, acceptanceprovider.AuthenticatedSubject{Account: self.Account, Program: self.Program}, ""); err != nil || why != "rights:not_granted" {
		t.Errorf("the job standing of a runtime image: %q %v", why, err)
	}
	hold := standingPolicy(r)(ctx, resourceservice.Subject{Account: self.Account, Program: self.Program}, resourceservice.ActionHold, instrument.Card0)
	if hold == nil || errors.Is(hold, resourceservice.ErrPolicyUnavailable) {
		t.Errorf("the lease standing of a runtime image: %v", hold)
	}

}

// A lease renewal decides for the caller the lease service proved. On
// engine check's runtime the check's hold rule stands for the check's own
// process, so the check's lease is renewed; without that peer the rule reads
// not granted and the renewal revoked the lease within one renew interval.
func TestEngineCheckHoldRenewsForItsProvenCaller(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	r := testRights(t, t.TempDir())
	self, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	r.launcher = self
	subject := r.self()
	if err := r.policy.RegisterAction(resourceservice.ActionHold); err != nil {
		t.Fatal(err)
	}
	rule := rwire.PolicyRule{Subject: subject, Action: resourceservice.ActionHold, Resource: instrument.Card0, Permit: true}
	if _, err := r.policy.EnsureRules(t.Context(), []rwire.PolicyRule{rule}, rights.RuleEdit{By: subject, Why: engineCheckWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	who := resourceservice.Subject{Account: subject.Account, Program: subject.Program}
	standing := standingPolicy(r)
	if err := standing(t.Context(), who, resourceservice.ActionHold, instrument.Card0); err == nil {
		t.Fatal("a renewal with no caller stood on engine check's rule")
	}
	caller := resourceservice.WithCallerPeer(t.Context(), runtimeImagePeer(t, ""))
	if err := standing(caller, who, resourceservice.ActionHold, instrument.Card0); err != nil {
		t.Fatalf("the check's own renewal: %v", err)
	}
}

// Engine check's launcher is named by its process id and creation time: a
// process with the launcher's id and another creation time is no operator
// there (SERVING-GRANTS-FOLLOW-UPS).
func TestEngineCheckLauncherBindsCreationTime(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	r := testRights(t, t.TempDir())
	peer := runtimeImagePeer(t, "")
	self, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	if parent, err := identity.ParentProcess(); err != nil || parent.PID != os.Getppid() || parent.StartTime.After(self.StartTime) {
		t.Fatalf("ParentProcess: %+v %v", parent, err)
	}
	r.launcher = self
	if !r.ownProgramPeer(peer) {
		t.Fatal("the launcher is not its runtime's operator")
	}
	r.launcher.StartTime = self.StartTime.Add(-time.Second)
	if r.ownProgramPeer(peer) {
		t.Error("a process reusing the launcher's id is the runtime's operator")
	}
	r.launcher = identity.Process{PID: self.PID}
	if r.ownProgramPeer(peer) {
		t.Error("a launcher without a creation time is the runtime's operator")
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func slicesContainsAction(rules []installationRule, action string) bool {
	for _, rule := range rules {
		if rule.Action == action {
			return true
		}
	}
	return false
}

func slicesContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
