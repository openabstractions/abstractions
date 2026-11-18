package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// responderView is what the responder helper process prints for one call.
type responderView struct {
	Outcome string `json:"outcome"`
	Effect  string `json:"effect,omitempty"`
	Target  string `json:"target,omitempty"`
	Record  string `json:"record,omitempty"`
	Records []struct {
		ID      string   `json:"id"`
		Options []string `json:"options"`
	} `json:"records,omitempty"`
}

// TestAsksResponderHelper is the body of a copied test executable: a program
// other than the in-process runtime that probes as itself ("probe") or calls
// responder@1 ("responder"). It does nothing in a normal test run.
func TestAsksResponderHelper(t *testing.T) {
	role := os.Getenv("OA_RESPONDER_HELPER")
	if role == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("OA_RESPONDER_ARGS")), &args); err != nil || len(args) < 3 {
		fmt.Fprintln(os.Stderr, "responder helper arguments:", err)
		os.Exit(2)
	}
	endpoint, runtimeProgram := args[0], args[1]
	if role == "probe" {
		exitOnFailure(probeCommand(append(args[2:], "--endpoint", endpoint, "--runtime-program", runtimeProgram, "--json"), os.Stdout, os.Stderr))
		os.Exit(0)
	}
	who, _, err := principal()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	expected := listen.ServerExpectation{Principal: who, Program: runtimeProgram}
	if role == "permission-wait" {
		if len(args) != 3 || !asks.ValidRequestKey(args[2]) {
			fmt.Fprintln(os.Stderr, "permission-wait helper needs the fixture's question ID")
			os.Exit(2)
		}
		view, err := readPermissionWaitFixture(ctx, listen.FrameClient{Endpoint: endpoint, Server: &expected}, args[2])
		if err == nil {
			err = json.NewEncoder(os.Stdout).Encode(view)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	machine := client.NewVerified(endpoint, expected)
	if role == "wait" {
		wait, err := machine.ResolveAsksResponderWait(ctx, local)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		outcomes := make([]string, 0, 2)
		var ids []string
		for range 2 {
			page, err := wait.WithContext(ctx).ListWaiting("", 16)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			outcomes = append(outcomes, page.Outcome.String())
			ids = append(ids, page.IDs...)
		}
		if err := json.NewEncoder(os.Stdout).Encode(responderWaitView{PID: os.Getpid(), Outcomes: outcomes, IDs: ids}); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	responder, err := machine.ResolveAsksResponder(ctx, local)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var view responderView
	switch args[2] {
	case "list":
		page, err := responder.WithContext(ctx).ListAnswerable("", 16)
		// A directory transaction may temporarily invalidate answerer facts.
		// Await the read through the public responder, retaining its refusal.
		for err == nil && page.Outcome.String() == "unavailable" && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Millisecond):
			}
			page, err = responder.WithContext(ctx).ListAnswerable("", 16)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		view.Outcome = page.Outcome.String()
		for _, r := range page.Records {
			view.Records = append(view.Records, struct {
				ID      string   `json:"id"`
				Options []string `json:"options"`
			}{r.ID, r.Options})
		}
	case "answer":
		out, err := responder.WithContext(ctx).Answer(args[3], args[4])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		view.Outcome, view.Effect, view.Target = out.Outcome.String(), out.Effect.String(), out.TargetOutcome
		if out.Record != nil {
			view.Record = out.Record.ID
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(view); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

type responderWaitView struct {
	PID      int
	Outcomes []string
	IDs      []string
}

// runHelper runs a copied test executable in one role and decodes its output.
func runHelper(t *testing.T, program string, options runtimeFlags, role string, args ...string) []byte {
	t.Helper()
	exe := testProgram(t)
	encoded, err := json.Marshal(append([]string{options.endpoint, filepath.Clean(exe)}, args...))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(program, "-test.run=^TestAsksResponderHelper$")
	command.Env = append(os.Environ(), "OA_RESPONDER_HELPER="+role, "OA_RESPONDER_ARGS="+string(encoded))
	var out, diagnostics bytes.Buffer
	command.Stdout, command.Stderr = &out, &diagnostics
	runErr := command.Run()
	if _, exited := runErr.(*exec.ExitError); runErr != nil && (!exited || role != "probe") {
		t.Fatalf("%s %v: %v\n%s", role, args, runErr, diagnostics.String())
	}
	return out.Bytes()
}

func respondAs(t *testing.T, program string, options runtimeFlags, args ...string) responderView {
	t.Helper()
	var view responderView
	out := runHelper(t, program, options, "responder", args...)
	if err := json.Unmarshal(out, &view); err != nil {
		t.Fatalf("responder %v printed %q: %v", args, out, err)
	}
	return view
}

func listsQuestion(view responderView, id string) bool {
	for _, r := range view.Records {
		if r.ID == id {
			return true
		}
	}
	return false
}

// delegate writes an exact, expiring question.answer permit for program.
func delegate(t *testing.T, options runtimeFlags, program, scope string, ttl time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	grant := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: program}, Action: asks.AnswerAction, Resource: scope, Permit: true}
	set, err := operator.SetRuleForContext(ctx, policy.Revision, grant, ttl, "delegated first-use answer under test")
	if err != nil || set.Outcome.String() != "applied" {
		t.Fatalf("delegation to %s %+v %v", program, set, err)
	}
}

func checkPermissionAnswerRefusal(t *testing.T, answer responderView) {
	t.Helper()
	if answer.Outcome != "forbidden" || answer.Record != "" || answer.Effect != "none" || answer.Target != "" {
		t.Fatalf("permission answer refusal disclosed or did work: %+v", answer)
	}
}

func TestExactDelegationsCannotAnswerPermissionsOverIPC(t *testing.T) {
	options := gatedRuntime(t)
	bin := probeBinary(t)
	responder := copyTestBinary(t, "oa-responder")
	if result, _ := probeAs(t, bin, options, "model", "resolve", "hf:org/model@not/a/revision"); result.Outcome != "forbidden" {
		t.Fatalf("first use %+v", result)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 || pending[0].About != bin {
		t.Fatalf("pending %+v", pending)
	}
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"allow", "refuse"} {
		scope, err := asks.FirstUseAnswerResource(bin, host.ModelLookupAction, "hf", option)
		if err != nil {
			t.Fatal(err)
		}
		delegate(t, options, responder, scope, 10*time.Minute)
	}
	target := rightsclient.Subject{Account: probeSelf().Account, Program: bin}
	before, err := operator.ReadRuleContext(ctx, target, host.ModelLookupAction, "hf")
	if err != nil || before.Outcome.String() != "unknown" {
		t.Fatal(before, err)
	}
	if page := respondAs(t, responder, options, "list"); page.Outcome != "page" || len(page.Records) != 0 {
		t.Fatalf("exact delegations listed a permission question: %+v", page)
	}
	for _, option := range []string{"allow", "refuse"} {
		checkPermissionAnswerRefusal(t, respondAs(t, responder, options, "answer", pending[0].ID, option))
	}
	after, err := operator.ReadRuleContext(ctx, target, host.ModelLookupAction, "hf")
	if err != nil || after.Outcome.String() != "unknown" || after.Revision != before.Revision {
		t.Fatalf("exact delegations changed the target or themselves: %+v %v", after, err)
	}
	pendingAgain := pendingFirstUse(t, options)
	if len(pendingAgain) != 1 || pendingAgain[0].ID != pending[0].ID {
		t.Fatalf("exact delegation closed the person's permission question: %+v", pendingAgain)
	}
}

// A hard link to the target's executable is the target under another path:
// delegated to answer the target's question, it reads forbidden and is never
// offered it (ASK-R3).
func TestAHardLinkOfTheTargetCannotAnswerItsQuestion(t *testing.T) {
	options := gatedRuntime(t)
	target := copyTestBinary(t, "oa-linked-target")
	link := filepath.Join(filepath.Dir(target), "oa-linked-helper"+filepath.Ext(target))
	if err := os.Link(target, link); err != nil {
		t.Skipf("hard links unavailable here: %v", err)
	}
	var result probeResult
	if out := runHelper(t, target, options, "probe", "model", "resolve", "hf:org/model@not/a/revision"); json.Unmarshal(out, &result) != nil || result.Outcome != "forbidden" {
		t.Fatalf("first use as the target printed %q", out)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 || !oasetup.SamePrograms(pending[0].About, target) {
		t.Fatalf("pending %+v, wanted a question about %s", pending, target)
	}
	scope, err := asks.FirstUseAnswerResource(pending[0].About, host.ModelLookupAction, "hf", "allow")
	if err != nil {
		t.Fatal(err)
	}
	delegate(t, options, link, scope, 10*time.Minute)
	if page := respondAs(t, link, options, "list"); page.Outcome != "page" || listsQuestion(page, pending[0].ID) {
		t.Fatalf("a hard link of the target was offered its question %+v", page)
	}
	if out := respondAs(t, link, options, "answer", pending[0].ID, "allow"); out.Outcome != "forbidden" || out.Effect == "applied" {
		t.Fatalf("a hard link of the target answered its question %+v", out)
	}
}

// A program delegated to answer the first-use question about itself reads
// forbidden and is never offered it (ASK-R3); its target rule stays unwritten.
func TestAProgramCannotAnswerItsOwnFirstUseQuestion(t *testing.T) {
	options := gatedRuntime(t)
	self := copyTestBinary(t, "oa-self-approver")
	var result probeResult
	if out := runHelper(t, self, options, "probe", "model", "resolve", "hf:org/model@not/a/revision"); json.Unmarshal(out, &result) != nil || result.Outcome != "forbidden" {
		t.Fatalf("first use as the helper printed %q", out)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 || !oasetup.SamePrograms(pending[0].About, self) {
		t.Fatalf("pending %+v, wanted a question about %s", pending, self)
	}
	scope, err := asks.FirstUseAnswerResource(pending[0].About, host.ModelLookupAction, "hf", "allow")
	if err != nil {
		t.Fatal(err)
	}
	delegate(t, options, pending[0].About, scope, 10*time.Minute)
	if page := respondAs(t, self, options, "list"); page.Outcome != "page" || listsQuestion(page, pending[0].ID) {
		t.Fatalf("the target was offered its own question %+v", page)
	}
	if out := respondAs(t, self, options, "answer", pending[0].ID, "allow"); out.Outcome != "forbidden" || out.Effect == "applied" {
		t.Fatalf("the target answered its own question %+v", out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	target := rightsclient.Subject{Account: probeSelf().Account, Program: pending[0].About}
	if read, err := operator.ReadRuleContext(ctx, target, host.ModelLookupAction, "hf"); err != nil || read.Outcome.String() != "unknown" {
		t.Fatalf("self-approval wrote the target rule %+v %v", read, err)
	}
	if still := pendingFirstUse(t, options); len(still) != 1 || still[0].ID != pending[0].ID {
		t.Fatalf("the question did not stay pending %+v", still)
	}
}
