package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

func TestRightsActivityOmitsUndoForBoundHostPermit(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	const action = inference.ActionComplete
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	r.policy.CurrentHostBinding = func(string) (string, bool) { return "fixture-binding", true }
	if err := r.policy.AdoptHostBindings(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	var rows []logstore.Record
	r.useLogs(remoteTestSink(func(row logstore.Record) error { rows = append(rows, row); return nil }))
	c := &rightsChanges{r: r, now: time.Now}
	subject := r.self()
	bound := rwire.PolicyRule{Subject: subject, Action: action, Resource: inference.ResourceHost("bound"), Permit: true}
	person := rwire.PolicyRule{Subject: subject, Action: action, Resource: inference.ResourceHost("explicit"), Permit: true}
	if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{bound}, rights.RuleEdit{By: subject, Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(subject, action, person.Resource, true); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []rwire.PolicyRule{bound, person} {
		result := c.applyNow(ctx, subject, rwire.PolicyChange{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}, routeAllowed)
		if result.State.Outcome != rwire.ChangeRequestOutcomeApplied {
			t.Fatalf("retire %s: %+v", rule.Resource, result)
		}
	}
	if len(rows) != 2 || rows[0].Attrs["undo"] != "" || !strings.Contains(rows[0].Attrs["change"], "Undo is unavailable for a permission tied to its host.") ||
		rows[1].Attrs["undo"] == "" || strings.Contains(rows[1].Attrs["change"], "Undo is unavailable") {
		t.Fatalf("activity after site-specific and person-rule edits: %+v", rows)
	}
}

// changeGate is one runtime of the shipped composition with the change gate
// on (rights RIGHTS-O17, asks ASK-O17). This test process is the command
// line: the runtime's own image, an operator program. panel makes its calls
// the Panel window's, the person's own clicks; elevated makes its token read
// elevated. Both are the only injections: the policy, the asks Book, the
// operator services and the transport are the runtime's own.
type changeGate struct {
	options  runtimeFlags
	panel    atomic.Bool
	elevated atomic.Bool
}

func startChangeGate(t *testing.T, lifetime time.Duration) *changeGate {
	t.Helper()
	return startChangeGateWithObserve(t, lifetime, nil)
}

func startChangeGateWithObserve(t *testing.T, lifetime time.Duration, observeStart func(string, time.Duration)) *changeGate {
	t.Helper()
	g := &changeGate{}
	g.options = gatedRuntimeWith(t, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return g.panel.Load() }
			r.peerElevated = func(*identity.Peer) bool { return g.elevated.Load() }
			r.composedChanges = func(c *rightsChanges) {
				c.launcherOf = testLauncherChain(t, c.r.owner)
				c.observeStart = observeStart
				if lifetime > 0 {
					c.lifetime = lifetime
				}
			}
		}
	})
	// The runtime listens before it has read its decision state.
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	if _, err := g.operator(t, ctx); err != nil {
		t.Fatalf("the permission service: %v", err)
	}
	return g
}

// operator resolves the rights operator, asking again while the runtime
// answers not_ready: the runtime reports it not ready for a moment whenever a
// read of its decision state misses the read budget.
func (g *changeGate) operator(t *testing.T, ctx context.Context) (*rightsclient.Operator, error) {
	t.Helper()
	return whileNotReady(ctx, func(ctx context.Context) (*rightsclient.Operator, error) {
		return fixtureMachine(t, g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	})
}

// command runs one rights command as the command line. While the runtime
// answers not_ready it waits for the operator and runs the command again, as
// the answer "Retry in a moment" asks; a not_ready answer changed nothing.
// The test's deadline ends the repeats.
func (g *changeGate) command(t *testing.T, args []string, out, diagnostics *bytes.Buffer) error {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for {
		out.Reset()
		diagnostics.Reset()
		err := rightsCommand(withRuntimeProgram(t, args), out, diagnostics)
		if err == nil || ctx.Err() != nil || !strings.Contains(err.Error()+out.String()+diagnostics.String(), "service resolution: not_ready:") {
			return err
		}
		if _, waited := g.operator(t, ctx); waited != nil {
			return err
		}
	}
}

// rights runs one rights command as the command line.
func (g *changeGate) rights(t *testing.T, args ...string) (rightsReply, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := g.command(t, append(args, "--endpoint", g.options.endpoint, "--json"), &out, &diagnostics)
	var reply rightsReply
	if out.Len() > 0 {
		if decodeErr := json.Unmarshal(out.Bytes(), &reply); decodeErr != nil {
			t.Fatalf("rights %v printed %q: %v", args, out.String(), decodeErr)
		}
	}
	return reply, err
}

// grantArgs grants (or with extra, denies) the probe the download job.
func (g *changeGate) grantArgs(program string, extra ...string) []string {
	return append([]string{"grant", "--program", program, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download")}, extra...)
}

// rule reads the probe's download rule: found or unknown.
func (g *changeGate) rule(t *testing.T, program string) rightsReply {
	t.Helper()
	read, err := g.rights(t, "read", "--program", program, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download"))
	if err != nil && read.Outcome != "unknown" {
		t.Fatalf("read the rule: %v %+v", err, read)
	}
	return read
}

// asPanel answers one question as the person in the Panel window.
func (g *changeGate) asPanel(t *testing.T, id, option string) askclient.OperatorDecision {
	t.Helper()
	g.panel.Store(true)
	defer g.panel.Store(false)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := fixtureMachine(t, g.options.endpoint).ResolveAsksOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := operator.AnswerQuestionIfPendingContext(ctx, id, option)
	if err != nil {
		t.Fatal(err)
	}
	return decision
}

// question reads the person's question for id as the Panel lists it.
func (g *changeGate) question(t *testing.T, id string) askclient.RecordMetadata {
	t.Helper()
	g.panel.Store(true)
	defer g.panel.Store(false)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := fixtureMachine(t, g.options.endpoint).ResolveAsksOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	records, err := operator.ListAllQuestionsContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.ID == id {
			return record
		}
	}
	t.Fatalf("no question %s", id)
	return askclient.RecordMetadata{}
}

// activity returns the Activity lines the runtime wrote to its log.
func (g *changeGate) activity(t *testing.T, want int) []map[string]string {
	t.Helper()
	path := filepath.Join(g.options.stateDir, "logging", "records.jsonl")
	var lines []map[string]string
	deadline := time.Now().Add(10 * time.Second)
	for {
		lines = nil
		if data, _ := readStoredLog(path); len(data) > 0 {
			scanner := bufio.NewScanner(bytes.NewReader(data))
			scanner.Buffer(make([]byte, 1<<20), 1<<20)
			for scanner.Scan() {
				var record struct {
					Msg   string            `json:"msg"`
					Attrs map[string]string `json:"attrs"`
				}
				if json.Unmarshal(scanner.Bytes(), &record) == nil && record.Attrs["oa_event"] == rightsChangeEvent {
					record.Attrs["msg"] = record.Msg
					lines = append(lines, record.Attrs)
				}
			}
		}
		if len(lines) >= want || time.Now().After(deadline) {
			return lines
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func exitCode(err error) int {
	var exit *oasetup.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return -1
}

// An unelevated command-line grant is a pending request: nothing changes
// until the person allows it in the runtime's popup, the command line cannot
// answer that popup itself, and Allow applies exactly that change, once,
// with an Activity line and its Undo. Not now changes nothing.
func TestCommandLineGrantWaitsForThePerson(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)

	pending, err := g.rights(t, append(g.grantArgs(bin), "--wait", "0s")...)
	if exitCode(err) != oasetup.ExitWaiting || pending.Outcome != "pending" || pending.Request == "" || pending.Expires == "" {
		t.Fatalf("an unelevated grant did not wait for the person: %v %+v", err, pending)
	}
	if read := g.rule(t, bin); read.Outcome != "unknown" {
		t.Fatalf("a pending grant changed the policy: %+v", read)
	}
	question := g.question(t, pending.Request)
	if question.Key != "rights.change" || !strings.HasPrefix(question.Text, "Let "+testLauncherWords+" give ") || question.Option != "" {
		t.Fatalf("the person's question: %+v", question)
	}

	// questions answer is not an answer path for an unelevated command line.
	var out, diagnostics bytes.Buffer
	err = questionsCommand(withRuntimeProgram(t, []string{"answer", pending.Request, "allow", "--endpoint", g.options.endpoint}), &out, &diagnostics)
	if exitCode(err) != oasetup.ExitRefusedCall || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("the command line answered its own request: %v %s%s", err, out.String(), diagnostics.String())
	}
	if read := g.rule(t, bin); read.Outcome != "unknown" {
		t.Fatalf("a refused answer changed the policy: %+v", read)
	}
	if again := g.question(t, pending.Request); again.Option != "" {
		t.Fatalf("a refused answer was recorded: %+v", again)
	}

	// The same request again joins the pending one.
	joined, err := g.rights(t, append(g.grantArgs(bin), "--wait", "0s")...)
	if exitCode(err) != oasetup.ExitWaiting || joined.Request != pending.Request {
		t.Fatalf("a repeated request made a second question: %v %+v", err, joined)
	}

	// The person allows it in the popup.
	if decision := g.asPanel(t, pending.Request, "allow"); decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("the person's Allow: %+v", decision)
	}
	var follow bytes.Buffer
	err = g.command(t, []string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint, "--json"}, &follow, &diagnostics)
	var followed requestsReply
	if json.Unmarshal(follow.Bytes(), &followed) != nil || err != nil || followed.Outcome != "applied" || len(followed.Requests) != 1 || followed.Requests[0].Exempt {
		t.Fatalf("the allowed request: %v %s", err, follow.String())
	}
	read := g.rule(t, bin)
	if read.Outcome != "found" || read.Record == nil || !read.Record.Rule.Permit || read.Record.SetBy.Program != probeSelf().Program {
		t.Fatalf("the allowed grant: %+v", read)
	}
	lines := g.activity(t, 1)
	if len(lines) != 1 || lines[0]["exempt"] != "false" || lines[0]["requester"] != "the command line" || lines[0]["undo"] == "" || !strings.HasPrefix(lines[0]["change"], "give ") {
		t.Fatalf("the Activity line of an allowed change: %+v", lines)
	}
	var undo changeUndo
	if err := json.Unmarshal([]byte(lines[0]["undo"]), &undo); err != nil || len(undo.Changes) != 1 || undo.Changes[0].Rule == nil || undo.After == nil || !undo.After.Present {
		t.Fatalf("the Undo of an allowed grant: %v %+v", err, undo)
	}

	// Not now changes nothing: a revoke the person refuses leaves the rule.
	revoke, err := g.rights(t, "revoke", "--program", bin, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download"), "--wait", "0s")
	if exitCode(err) != oasetup.ExitWaiting || revoke.Outcome != "pending" {
		t.Fatalf("an unelevated revoke: %v %+v", err, revoke)
	}
	g.asPanel(t, revoke.Request, "not_now")
	follow.Reset()
	err = g.command(t, []string{"requests", "--follow", revoke.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint, "--json"}, &follow, &diagnostics)
	if exitCode(err) != oasetup.ExitRefusedCall || !strings.Contains(follow.String(), `"refused"`) {
		t.Fatalf("a refused revoke: %v %s", err, follow.String())
	}
	if read := g.rule(t, bin); read.Outcome != "found" {
		t.Fatalf("a refused revoke removed the rule: %+v", read)
	}
}

// A command line whose own token is elevated is exempt while the
// elevated-callers default is on: its change applies at once and writes an
// Activity line with Undo. Switched off, it asks again.
func TestElevatedCommandLineIsExemptUntilTheSwitchIsOff(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	g.elevated.Store(true)

	applied, err := g.rights(t, append(g.grantArgs(bin, "--deny"), "--wait", "0s")...)
	if err != nil || applied.Outcome != "applied" || applied.Request == "" {
		t.Fatalf("an elevated grant was not exempt: %v %+v", err, applied)
	}
	if read := g.rule(t, bin); read.Outcome != "found" || read.Record.Rule.Permit {
		t.Fatalf("the exempt deny: %+v", read)
	}
	lines := g.activity(t, 1)
	if len(lines) != 1 || lines[0]["exempt"] != "true" || lines[0]["msg"] != "Rights changed by the command line running as administrator" || lines[0]["undo"] == "" {
		t.Fatalf("the exempt change's Activity line: %+v", lines)
	}
	// The exempt change is listed among this program's requests.
	var out, diagnostics bytes.Buffer
	if err := g.command(t, []string{"requests", "--endpoint", g.options.endpoint, "--json"}, &out, &diagnostics); err != nil || !strings.Contains(out.String(), `"exempt":true`) {
		t.Fatalf("the exempt change is not listed: %v %s", err, out.String())
	}

	// The person turns the switch off in the Panel.
	g.panel.Store(true)
	off, err := g.rights(t, "defaults", "--off", rights.DefaultElevatedCallers)
	g.panel.Store(false)
	if err != nil || off.Outcome != "applied" {
		t.Fatalf("switching elevated-callers off: %v %+v", err, off)
	}
	pending, err := g.rights(t, "revoke", "--program", bin, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download"), "--wait", "0s")
	if exitCode(err) != oasetup.ExitWaiting || pending.Outcome != "pending" {
		t.Fatalf("with the switch off, an elevated revoke did not ask: %v %+v", err, pending)
	}
	if read := g.rule(t, bin); read.Outcome != "found" {
		t.Fatalf("a pending revoke changed the policy: %+v", read)
	}
	if n := len(g.activity(t, 1)); n != 1 {
		t.Fatalf("a pending change wrote an Activity line: %d", n)
	}
}

// A request nobody answers expires after its lifetime: the question goes,
// a late Allow does nothing, and the policy never changes.
func TestUnansweredChangeRequestExpires(t *testing.T) {
	g := startChangeGate(t, 1500*time.Millisecond)
	bin := probeBinary(t)

	pending, err := g.rights(t, append(g.grantArgs(bin), "--wait", "0s")...)
	if exitCode(err) != oasetup.ExitWaiting || pending.Outcome != "pending" {
		t.Fatalf("an unelevated grant: %v %+v", err, pending)
	}
	var follow, diagnostics bytes.Buffer
	err = g.command(t, []string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint, "--json"}, &follow, &diagnostics)
	if exitCode(err) != oasetup.ExitRefusedCall || !strings.Contains(follow.String(), `"expired"`) {
		t.Fatalf("an unanswered request did not expire: %v %s", err, follow.String())
	}
	if decision := g.asPanel(t, pending.Request, "allow"); decision.Outcome == askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("an expired request's question was answered: %+v", decision)
	}
	time.Sleep(200 * time.Millisecond)
	if read := g.rule(t, bin); read.Outcome != "unknown" {
		t.Fatalf("an expired request changed the policy: %+v", read)
	}
	if n := len(g.activity(t, 0)); n != 0 {
		t.Fatalf("an expired request wrote an Activity line: %d", n)
	}
}

// A person's repeated answer is written: from the Panel window, through an
// allowed question and from an elevated command line, the same grant again
// restamps the rule and changes the rights file.
func TestPersonRepeatedAnswerIsWritten(t *testing.T) {
	for _, route := range []string{"panel", "question", "command_line"} {
		t.Run(route, func(t *testing.T) {
			g := startChangeGate(t, 0)
			bin := probeBinary(t)
			path := filepath.Join(g.options.stateDir, "rights", "decisions.json")
			grant := func() {
				t.Helper()
				switch route {
				case "panel":
					g.panel.Store(true)
					defer g.panel.Store(false)
				case "command_line":
					g.elevated.Store(true)
					defer g.elevated.Store(false)
				}
				applied, err := g.rights(t, append(g.grantArgs(bin), "--wait", "0s")...)
				if route != "question" {
					if err != nil || applied.Outcome != "applied" {
						t.Fatalf("the grant: %v %+v", err, applied)
					}
					return
				}
				if exitCode(err) != oasetup.ExitWaiting || applied.Outcome != "pending" {
					t.Fatalf("the grant did not ask: %v %+v", err, applied)
				}
				if decision := g.asPanel(t, applied.Request, "allow"); decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
					t.Fatalf("the person's Allow: %+v", decision)
				}
				var follow, diagnostics bytes.Buffer
				if err := g.command(t, []string{"requests", "--follow", applied.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint, "--json"}, &follow, &diagnostics); err != nil {
					t.Fatalf("the allowed request: %v %s", err, follow.String())
				}
			}
			grant()
			first := g.rule(t, bin)
			before, err := os.ReadFile(path)
			if err != nil || first.Outcome != "found" {
				t.Fatalf("the first grant: %v %+v", err, first)
			}
			grant()
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			again := g.rule(t, bin)
			if bytes.Equal(before, after) || again.Record == nil || again.Record.SetAt == first.Record.SetAt || !again.Record.Rule.Permit {
				t.Fatalf("the repeated answer was not written: before %+v after %+v", first.Record, again.Record)
			}
		})
	}
}
