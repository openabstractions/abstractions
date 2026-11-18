package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// choiceView is what the shared-choice helper process prints for one call.
type choiceView struct {
	Outcome       string   `json:"outcome"`
	ID            string   `json:"id,omitempty"`
	IDs           []string `json:"ids,omitempty"`
	Complete      bool     `json:"complete,omitempty"`
	ReplayUntilMS int64    `json:"replay_until_ms,omitempty"`
}

// TestSharedChoiceHelper is the body of a copied test executable: an
// application using its own choices, or a program using responder@1.
func TestSharedChoiceHelper(t *testing.T) {
	if os.Getenv("OA_CHOICE_HELPER") == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("OA_CHOICE_ARGS")), &args); err != nil || len(args) < 3 {
		fmt.Fprintln(os.Stderr, "choice helper arguments:", err)
		os.Exit(2)
	}
	who, _, err := principal()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(args[0], listen.ServerExpectation{Principal: who, Program: args[1]})
	var view choiceView
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	switch args[2] {
	case "share", "own-answer", "own-dismiss":
		choices, err := machine.ResolveAsksApplicationV2(ctx, local)
		if err != nil {
			fail(err)
		}
		if args[2] != "share" {
			replay, err := strconv.ParseInt(args[4], 10, 64)
			if err != nil {
				fail(err)
			}
			ref := askswire.RequestRef{Key: args[3], ReplayUntilMs: replay}
			var out askclient.ChoiceDecision
			if args[2] == "own-answer" {
				out, err = choices.AnswerContext(ctx, ref, "keep")
			} else {
				out, err = choices.DismissContext(ctx, ref)
			}
			if err != nil {
				fail(err)
			}
			view.Outcome = out.Outcome.String()
			break
		}
		now := time.Now()
		q := askswire.ChoiceRequest{RequestRef: askswire.RequestRef{Key: args[3], ReplayUntilMs: now.Add(time.Hour).UnixMilli()}, Title: "The output already exists",
			Options: []askswire.ChoiceOption{{ID: "replace", Label: "Replace"}, {ID: "keep", Label: "Keep"}, {ID: "cancel", Label: "Cancel"}}, PendingUntilMs: now.Add(10 * time.Minute).UnixMilli()}
		out, err := choices.ShareContext(ctx, q, []string{"keep", "cancel"})
		if err != nil {
			fail(err)
		}
		view.Outcome, view.ID = out.Outcome.String(), out.ID
		view.ReplayUntilMS = q.RequestRef.ReplayUntilMs
	case "waiting":
		wait, err := machine.ResolveAsksResponderWait(ctx, local)
		if err != nil {
			fail(err)
		}
		page, err := wait.ListWaitingContext(ctx, "", 16)
		if err != nil {
			fail(err)
		}
		view.Outcome, view.IDs, view.Complete = page.Outcome.String(), page.IDs, page.Complete
	case "list", "answer":
		responder, err := machine.ResolveAsksResponder(ctx, local)
		if err != nil {
			fail(err)
		}
		if args[2] == "list" {
			page, err := responder.ListChoicesContext(ctx, "", 16)
			// Readiness follows the current role transaction through the public
			// responder. Persistent unavailable still fails this bounded call.
			for err == nil && page.Outcome.String() == "unavailable" && ctx.Err() == nil {
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Millisecond):
				}
				page, err = responder.ListChoicesContext(ctx, "", 16)
			}
			if err != nil {
				fail(err)
			}
			view.Outcome = page.Outcome.String()
			for _, c := range page.Choices {
				view.IDs = append(view.IDs, c.ID)
			}
		} else {
			out, err := responder.AnswerChoiceContext(ctx, args[3], args[4])
			if err != nil {
				fail(err)
			}
			view.Outcome = out.Outcome.String()
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(view); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func choiceAs(t *testing.T, program string, options runtimeFlags, args ...string) choiceView {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(append([]string{options.endpoint, filepath.Clean(exe)}, args...))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(program, "-test.run=^TestSharedChoiceHelper$")
	command.Env = append(os.Environ(), "OA_CHOICE_HELPER=1", "OA_CHOICE_ARGS="+string(encoded))
	var out, diagnostics bytes.Buffer
	command.Stdout, command.Stderr = &out, &diagnostics
	if err := command.Run(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, diagnostics.String())
	}
	var view choiceView
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		t.Fatalf("%v printed %q: %v", args, out.String(), err)
	}
	return view
}

// Question 67: shared-choice decisions stay with the person and requester.
func TestSharedChoiceResponderIsOffOverIPC(t *testing.T) {
	options := gatedRuntime(t)
	requester := copyTestBinary(t, "oa-app")
	assistant := copyTestBinary(t, "oa-assistant")
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	set := func(program, action, resource string, ttl time.Duration) {
		t.Helper()
		policy, err := operator.ListPolicyContext(ctx, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		rule := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: program}, Action: action, Resource: resource, Permit: true}
		if edit, err := operator.SetRuleForContext(ctx, policy.Revision, rule, ttl, "shared choice test"); err != nil || edit.Outcome.String() != "applied" {
			t.Fatalf("set %s %s: %+v %v", program, action, edit, err)
		}
	}
	set(requester, "abstraction.asks/question.ask", "account", time.Hour)
	shared := choiceAs(t, requester, options, "share", "output")
	if shared.Outcome != "pending" || shared.ID == "" {
		t.Fatalf("share %+v", shared)
	}
	if view := choiceAs(t, assistant, options, "list"); view.Outcome != "page" || len(view.IDs) != 0 {
		t.Fatalf("a program never enrolled was offered %+v", view)
	}
	set(requester, asks.AnswerAction, rights.MetaScopeApps, rights.MetaRuleLapse)
	if view := choiceAs(t, requester, options, "list"); view.Outcome != "page" || len(view.IDs) != 0 {
		t.Fatalf("the requester was offered its own choice %+v", view)
	}
	if view := choiceAs(t, requester, options, "answer", shared.ID, "keep"); view.Outcome != "forbidden" {
		t.Fatalf("the requester answered its own choice %+v", view)
	}
	set(assistant, asks.AnswerAction, rights.MetaScopeApps, time.Hour)
	enrollment := func() rightsclient.RuleRead {
		t.Helper()
		read, err := operator.ReadRuleContext(ctx, rightsclient.Subject{Account: probeSelf().Account, Program: assistant}, asks.AnswerAction, rights.MetaScopeApps)
		if err != nil || read.Record == nil {
			t.Fatalf("enrollment %+v %v", read, err)
		}
		return read
	}
	asksOperator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	readChoice := func() askclient.ChoiceDetails {
		t.Helper()
		details, err := asksOperator.ReadChoiceDetailsContext(ctx, shared.ID)
		if err != nil || details.Choice.Record == nil || !samePrograms(details.AskerProgram, requester) {
			t.Fatalf("choice details %+v %v", details, err)
		}
		return details
	}
	before := enrollment()
	pending := readChoice()
	if pending.Choice.Record.State != askclient.ChoiceStatePending {
		t.Fatalf("shared choice was not pending: %+v", pending)
	}
	view := choiceAs(t, assistant, options, "list")
	if view.Outcome != "page" || len(view.IDs) != 0 {
		t.Fatalf("the enrolled assistant's page %+v", view)
	}
	for range 2 {
		if waiting := choiceAs(t, assistant, options, "waiting"); waiting.Outcome != "page" || !waiting.Complete || len(waiting.IDs) != 0 {
			t.Fatalf("the enrolled assistant's waiting page %+v", waiting)
		}
	}
	if denied := choiceAs(t, assistant, options, "answer", shared.ID, "replace"); denied.Outcome != "forbidden" {
		t.Fatalf("a reserved option was answered %+v", denied)
	}
	if denied := choiceAs(t, assistant, options, "answer", shared.ID, "keep"); denied.Outcome != "forbidden" {
		t.Fatalf("a shared option was answered %+v", denied)
	}
	if current := readChoice(); !reflect.DeepEqual(current, pending) {
		t.Fatalf("a refused answer changed the choice: %+v then %+v", pending, current)
	}
	if audit, err := asksOperator.ListAnswersContext(ctx, "", 16); err != nil || len(audit.Answers) != 0 {
		t.Fatalf("a refused answer changed the audit: %+v %v", audit, err)
	}
	if answer, err := asksOperator.AnswerChoiceContext(ctx, shared.ID, "keep"); err != nil || answer.Outcome != askclient.ChoiceDecisionOutcomeAnswered {
		t.Fatalf("the person could not answer: %+v %v", answer, err)
	}
	answered := readChoice()
	if answered.AnsweredVia == nil || *answered.AnsweredVia != askclient.ChoiceRouteOperator {
		t.Fatalf("the person's answer lost its route: %+v", answered)
	}
	if denied := choiceAs(t, assistant, options, "answer", shared.ID, "keep"); denied.Outcome != "forbidden" {
		t.Fatalf("assistant answered a settled choice: %+v", denied)
	}
	if current := readChoice(); !reflect.DeepEqual(current, answered) {
		t.Fatalf("a refused replay changed the person's answer: %+v", current)
	}
	if after := enrollment(); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusals changed the assistant's enrollment: %+v then %+v", before, after)
	}
	for operation, want := range map[string]string{"own-answer": "answered", "own-dismiss": "dismissed"} {
		request := choiceAs(t, requester, options, "share", operation)
		if request.Outcome != "pending" || request.ReplayUntilMS == 0 {
			t.Fatalf("requester did not share its choice: %+v", request)
		}
		result := choiceAs(t, requester, options, operation, operation, strconv.FormatInt(request.ReplayUntilMS, 10))
		if result.Outcome != want {
			t.Fatalf("requester's %s: %+v", operation, result)
		}
	}
}

func TestSharedChoiceResponderRefusesRetainedReplay(t *testing.T) {
	f := newAnswererFixture(t)
	now := f.clock
	request := askswire.ChoiceRequest{RequestRef: askswire.RequestRef{Key: "retained-choice", ReplayUntilMs: now.Add(time.Hour).UnixMilli()},
		Title: "Keep the existing output", Options: []askswire.ChoiceOption{{ID: "keep", Label: "Keep"}}, PendingUntilMs: now.Add(time.Minute).UnixMilli()}
	pending, err := f.a.book.AskChoiceAs("choice-owner", f.comfy.Program, request, []string{"keep"}, listen.Seen{}, asks.Publisher{}, nil)
	if err != nil || pending.Outcome != askswire.ChoiceOutcomePending {
		t.Fatalf("share: %+v %v", pending, err)
	}
	// Seed a previously saved answer through the Book's trusted host callback.
	saved, recorded, err := f.a.book.AnswerSharedChoice(pending.ID, "keep", f.answerer.Program, func(asks.ChoiceCandidate) error { return nil })
	if err != nil || !recorded || saved.Outcome != askswire.ChoiceDecisionOutcomeAnswered {
		t.Fatalf("seed retained answer: %+v %t %v", saved, recorded, err)
	}
	before, _, revision, err := f.a.book.AuditedAnswers()
	if err != nil || len(before) != 1 {
		t.Fatalf("read retained audit: %+v %v", before, err)
	}
	savedBook, err := os.ReadFile(f.bookPath)
	if err != nil {
		t.Fatal(err)
	}
	_, recorded, err = f.a.book.AnswerSharedChoice(pending.ID, "keep", f.answerer.Program, func(c asks.ChoiceCandidate) error {
		effect, err := f.a.authorizeChoiceAnswerer(t.Context(), nil, c)
		if effect != nil {
			t.Error("refused replay produced an enrollment effect")
		}
		return err
	})
	if recorded || !errors.Is(err, asks.ErrAnswererForbidden) {
		t.Fatalf("retained answer replay: recorded=%t err=%v", recorded, err)
	}
	kept, found, err := f.a.book.ChoiceAttributed(pending.ID)
	if err != nil || !found || !reflect.DeepEqual(&kept.Record, saved.Record) {
		t.Fatalf("retained answer changed: %+v %v", kept, err)
	}
	if after, _, current, err := f.a.book.AuditedAnswers(); err != nil || current != revision || !reflect.DeepEqual(before, after) {
		t.Fatalf("retained audit changed: %+v %v", after, err)
	}
	if after, err := os.ReadFile(f.bookPath); err != nil || !bytes.Equal(savedBook, after) {
		t.Fatalf("a refused replay changed the Book bytes: %v", err)
	}
}
