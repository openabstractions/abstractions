//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	rightsbase "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The source fixture uses the real admitted gateway and native responder.
// Its person decisions are isolated Book/operator fixture actions.
//
// The existing answering services refuse a native MCP connector even when
// the runtime proves its launcher and the person enrolled that launcher.
// The copied test executable has no signer, so this fixture recognizes that
// exact launcher through the signer seam after native identity capture.
func TestMessagesAsksNativeMCPRefusesAnEnrolledConnector(t *testing.T) {
	launcherProgram := copyTestBinary(t, "fixture-agent")
	var provenLauncher atomic.Bool
	identified := launcherIdentified
	launcherIdentified = func(parent *identity.Peer, program string) bool {
		if samePrograms(program, launcherProgram) {
			provenLauncher.Store(true)
			return true
		}
		return identified(parent, program)
	}
	t.Cleanup(func() { launcherIdentified = identified })
	run, _ := messages1608Fixture(t)
	helper := filepath.Join(t.TempDir(), "oa-codex-integration.exe")
	writeMessagesGatewayFixture(t, helper)
	descriptor := wire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "Native Asks fixture", Program: identity.NormalizeSubjectProgram(helper)}
	if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	agent1478Set(t, run, descriptor.Name, "", true)
	keep := agent1478Question(t, run, descriptor.Name)
	answer(t, run.f, keep.ID, "keep")
	agent1478Wait(t, run, descriptor.Name, "enrolled")
	a, policy := run.f.a, run.f.a.rights
	policy.applications = run.d
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal("native fixture eligibility preparation", err)
	}
	launcher := rights.Subject{Account: policy.owner, Program: identity.NormalizeSubjectProgram(launcherProgram)}
	if edit := run.f.enroll(t, launcher); edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatal("fixture person could not enroll the launcher", edit)
	}
	appEndpoint := fullEndpoint(t, "asks1876-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	apps.messages, err = openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	a.endpoint = fullEndpoint(t, "asks1876-questions")
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "asks1876-runtime"), LogEndpoint: fullEndpoint(t, "asks1876-log"), ConfigEndpoint: fullEndpoint(t, "asks1876-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	a.configure(&opts)
	opts.RightsPolicy, opts.RightsEndpoint = policy.policy, fullEndpoint(t, "asks1876-rights")
	host, err := facaderuntime.Listen(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	config, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
	}{opts.Endpoint, t.TempDir(), descriptor.Name, "asks-fixture", runtimeExpectation(t)})
	if err != nil {
		t.Fatal(err)
	}
	launch, err := json.Marshal([]string{helper, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, launcherProgram)
	cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config), agentLauncherEnv+"="+string(launch))
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("native gateway diagnostics: %s", diagnostics.String())
		}
	})
	session, err := mcp.NewClient(&mcp.Implementation{Name: "untrusted-vendor-label", Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal("native gateway connection", err, diagnostics.String())
	}
	defer session.Close()
	inventory, err := gateway.DiscloseAll(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range inventory {
		names[tool.Name] = true
	}
	for _, name := range gateway.AsksToolNames() {
		if !names[name] {
			t.Fatal("missing existing Asks observation tool", name)
		}
	}
	for _, name := range gateway.AsksAnsweringToolNames() {
		if names[name] {
			t.Fatal("connector advertised an answering tool", name)
		}
	}

	routine := run.f.ask(t, run.f.comfy, grants.ModelLookupAction, "hf")
	deadline := a.book.PendingUntil(routine)
	if !deadline.After(routine.Asked) {
		t.Fatal("person's routine question has no deadline", routine.ID, deadline)
	}
	_, bookBefore, err := a.book.ApplicationHistoryScoped()
	if err != nil {
		t.Fatal(err)
	}
	rightsBefore := run.f.revision(t)

	for _, name := range gateway.AsksAnsweringToolNames() {
		args := map[string]any{}
		if name != "oa_asks_request_answering" {
			args = map[string]any{"id": routine.ID, "option": "allow"}
		}
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || !out.IsError || len(out.Content) != 1 {
			t.Fatal(name, out, err)
		}
		text, ok := out.Content[0].(*mcp.TextContent)
		if !ok || text.Text != gateway.AsksAnsweringRefusal {
			t.Fatal("connector did not get the existing refusal", name, out)
		}
	}

	read := func(name string, args any) []byte {
		t.Helper()
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError || len(out.Content) != 1 {
			t.Fatal(name, out, err)
		}
		text, ok := out.Content[0].(*mcp.TextContent)
		if !ok || text.Meta["org.openabstractions/untrusted"] != true {
			t.Fatal("Asks trust metadata", out)
		}
		if strings.HasPrefix(text.Text, "{") {
			return []byte(text.Text)
		}
		_, raw, ok := strings.Cut(text.Text, "\n")
		if !ok {
			t.Fatal("Asks result boundary", text.Text)
		}
		return []byte(raw)
	}
	if page, err := askwire.DecodeOperatorPage(read("oa_asks_list_answerable", gateway.AsksPageInput{Limit: 64})); err != nil ||
		page.Outcome != askwire.OperatorPageOutcomeForbidden || len(page.Records) != 0 {
		t.Fatal("connector observed answerable questions", page, err)
	}
	if page, err := askwire.DecodeAnswerableChoicePage(read("oa_asks_list_choices", gateway.AsksPageInput{Limit: 64})); err != nil ||
		page.Outcome != askwire.OperatorPageOutcomeForbidden || len(page.Choices) != 0 {
		t.Fatal("connector observed shared choices", page, err)
	}
	var observed gateway.AsksWatchResult
	if err := json.Unmarshal(read("oa_asks_watch", gateway.AsksWatchInput{}), &observed); err != nil ||
		observed.Outcome != "forbidden" || observed.Revision != "" || len(observed.Items) != 0 {
		t.Fatal("connector Asks watch exposed an observation", observed, err)
	}
	var watch struct {
		Outcome string `json:"outcome"`
		gateway.WatchMetadata
	}
	watchPage := read(gateway.ToolMessagesWatch, gateway.MessagesWatchInput{})
	if err := json.Unmarshal(watchPage, &watch); err != nil ||
		watch.Outcome != "page" || watch.AsksWake != "" || watch.OldestAsksWake != "" || watch.WaitingAsksWake != "" ||
		watch.AnswerableAsks == nil || *watch.AnswerableAsks != 0 || watch.WaitingAsks == nil || *watch.WaitingAsks != 0 {
		t.Fatalf("connector Messages watch did not report empty Asks wake state: %s (%v)", watchPage, err)
	}
	if !provenLauncher.Load() {
		t.Fatal("native responder never proved the enrolled launcher")
	}

	_, bookAfter, err := a.book.ApplicationHistoryScoped()
	if err != nil || bookAfter != bookBefore || run.f.revision(t) != rightsBefore {
		t.Fatal("connector changed the question book or rights", bookBefore, bookAfter, err)
	}
	pending, found, err := a.book.ApplicationRecord(routine.ID)
	if err != nil || !found || !pending.Pending() || pending.AnsweredBy != "" || pending.Answerer != "" ||
		!a.book.PendingUntil(pending).Equal(deadline) {
		t.Fatal("person's original pending question or deadline changed", pending, err)
	}
	if got := policy.policy.Decide(run.f.comfy, grants.ModelLookupAction, "hf"); got.Outcome != rights.DecisionOutcomeNotGranted {
		t.Fatal("connector applied an effect", got)
	}

	// The fixture's person can still answer the original occurrence and apply
	// the ordinary first-use effect through the operator path.
	answered, outcome, err := a.book.AnswerApplication(routine.ID, "allow")
	if err != nil || outcome != "answered" || answered.AnsweredBy != asks.AnsweredByOperator || answered.Answerer != "" {
		t.Fatal("person could not answer the original occurrence", answered, outcome, err)
	}
	if edit, err := a.applyOperatorAllow(ctx, run.f.panel, rightsBefore, routine.ID, func() error { return nil }); err != nil ||
		edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatal("person's routine answer did not apply", edit, err)
	}
	if got := policy.policy.Decide(run.f.comfy, grants.ModelLookupAction, "hf"); got.Outcome != rights.DecisionOutcomePermitted {
		t.Fatal("person's permission did not reach the caller", got)
	}

	checkConnectorPermissionObservations(t, ctx, run.f, launcherProgram, launcher, opts.Endpoint)
}

const connectorPermissionProbeEnv = "OA_TEST_CONNECTOR_PERMISSION_OBSERVATIONS"

// The same native fixture completed both launches and all six observations in
// 9.24s (gotest-20261201-124949-40396.log). Each observation had at least 0.76s
// spare on its existing 10s limit, well below a full 30s server wait.
const connectorPermissionObservationBudget = 10 * time.Second
const connectorPermissionObservationWaitMS = 30_000

type connectorPermissionProbe struct {
	Endpoint  string
	Server    listen.ServerExpectation
	Questions [3]string
}

func checkConnectorPermissionObservations(t *testing.T, ctx context.Context, f *answererFixture, launcherProgram string, launcher rights.Subject, endpoint string) {
	t.Helper()
	probeProgram := copyTestBinary(t, "oa-codex-integration")
	owner := rights.Subject{Account: launcher.Account, Program: identity.NormalizeSubjectProgram(probeProgram)}
	// Seed retained legacy occurrences through the fixture's trusted admission.
	// The connector only observes these IDs over permission@1.
	own := f.ask(t, owner, asks.AnswerAction, rightsbase.MetaScopeApps)
	launcherQuestion := f.ask(t, launcher, asks.AnswerAction, rightsbase.MetaScopeApps)
	other := f.ask(t, f.lemonade, asks.AnswerAction, rightsbase.MetaScopeApps)
	probe := connectorPermissionProbe{
		Endpoint:  endpoint,
		Server:    runtimeExpectation(t),
		Questions: [3]string{own.ID, launcherQuestion.ID, other.ID},
	}
	raw, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	child, err := json.Marshal([]string{probeProgram, "-test.run=^TestMessagesAsksPermissionObservationPeer$", "-test.count=1", "-test.v"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(ownPending bool) {
		t.Helper()
		_, bookBefore, err := f.a.book.ApplicationHistoryScoped()
		if err != nil {
			t.Fatal(err)
		}
		rightsBefore := f.revision(t)
		deadline := f.a.book.NextDeadline()
		cmd := exec.CommandContext(ctx, launcherProgram)
		cmd.Env = append(os.Environ(), agentLauncherEnv+"="+string(child), connectorPermissionProbeEnv+"="+string(raw))
		output, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(output, []byte("--- PASS: TestMessagesAsksPermissionObservationPeer")) {
			t.Fatalf("native permission observation (pending=%t): %v: %s", ownPending, err, output)
		}
		_, bookAfter, err := f.a.book.ApplicationHistoryScoped()
		if err != nil || bookAfter != bookBefore || f.revision(t) != rightsBefore || !f.a.book.NextDeadline().Equal(deadline) {
			t.Fatalf("permission observation changed the person's Book, Rights or deadline (pending=%t): %v", ownPending, err)
		}
		record, found, err := f.a.book.ApplicationRecord(own.ID)
		if err != nil || !found || record.Pending() != ownPending || !f.a.book.PendingUntil(record).Equal(f.a.book.PendingUntil(own)) {
			t.Fatal("connector's recorded occurrence or deadline changed", record, err)
		}
	}
	check(true)
	answer(t, f, own.ID, "allow")
	check(false)
}

func observeConnectorPermission(ctx context.Context, question string, observe func(context.Context, string, int64) (askwire.PendingQuestion, error)) (askwire.PendingQuestion, error) {
	wait, cancel := context.WithTimeout(ctx, connectorPermissionObservationBudget)
	defer cancel()
	return observe(wait, question, connectorPermissionObservationWaitMS)
}

func TestConnectorPermissionObservationKeepsItsWaitBound(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	_, err := observeConnectorPermission(ctx, "fixture", func(wait context.Context, question string, waitMS int64) (askwire.PendingQuestion, error) {
		if question != "fixture" || waitMS != connectorPermissionObservationWaitMS {
			t.Fatalf("observation request: question=%q, wait=%d", question, waitMS)
		}
		deadline, ok := wait.Deadline()
		if !ok || !deadline.Before(start.Add(time.Duration(waitMS)*time.Millisecond)) {
			t.Fatalf("caller deadline %v must precede the full server wait", deadline)
		}
		cancel()
		<-wait.Done()
		return askwire.PendingQuestion{}, wait.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked observation did not return the caller's cancellation: %v", err)
	}
}

func TestMessagesAsksPermissionObservationPeer(t *testing.T) {
	raw := os.Getenv(connectorPermissionProbeEnv)
	if raw == "" {
		return
	}
	var probe connectorPermissionProbe
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(probe.Endpoint, probe.Server)
	permission, err := machine.ResolveAsksPermission(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [3]askwire.PermissionOutcome{askwire.PermissionOutcomeForbidden, askwire.PermissionOutcomeUnknown, askwire.PermissionOutcomeUnknown} {
		got, err := observeConnectorPermission(ctx, probe.Questions[i], permission.ObserveQuestionContext)
		if err != nil || got.Observation.Outcome != want || got.Observation.Answer != nil ||
			got.Observation.PolicyRevision != "" || got.PendingUntilMs != 0 {
			t.Fatalf("native permission observation %d: %+v, want %s: %v", i, got, want, err)
		}
	}
}

// agentLauncherEnv makes a copied test binary stand in for an agent app: it
// starts the one child the variable names (a JSON argument list) with its
// own standard streams and waits for it (host_windows_test.go TestMain).
const agentLauncherEnv = "OA_TEST_AGENT_LAUNCHER"

func agentLauncherMain(raw string) int {
	var argv []string
	if err := json.Unmarshal([]byte(raw), &argv); err != nil || len(argv) == 0 {
		return 2
	}
	child := exec.Command(argv[0], argv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, agentLauncherEnv+"=") {
			child.Env = append(child.Env, entry)
		}
	}
	if err := child.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		return 1
	}
	return 0
}
