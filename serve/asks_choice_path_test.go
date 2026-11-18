package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"testing"
	"time"

	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// TestAppChoiceIsAnsweredAndTheAnswerIsSaved starts the runtime; an app
// offers the person a choice of two options, the person answers through the
// operator the question window uses, and the app reads the option chosen.
// After a restart of the runtime on the same state, the app reads the same
// answer again.
func TestAppChoiceIsAnsweredAndTheAnswerIsSaved(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	stop := startRevokeRuntime(t, options)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	app, err := machine.ResolveAsksApplicationV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	person, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	deadline, _ := ctx.Deadline()
	request := asksapi.ChoiceRequest{RequestRef: asksapi.RequestRef{Key: "export-format", ReplayUntilMs: deadline.Add(time.Hour).UnixMilli()},
		Title: "Save the picture as PNG or JPEG?", Options: []asksapi.ChoiceOption{{ID: "png", Label: "PNG"}, {ID: "jpeg", Label: "JPEG"}}, PendingUntilMs: deadline.UnixMilli()}
	if request.PendingUntilMs <= now.UnixMilli() {
		t.Fatal("no time left for the question")
	}
	pending, err := app.AskContext(ctx, request)
	if err != nil || pending.Outcome != asksapi.ChoiceOutcomePending {
		t.Fatalf("ask: %+v %v", pending, err)
	}
	page, err := person.ListChoicesContext(ctx, "", 64)
	found := false
	for _, record := range page.Records {
		found = found || record.ID == pending.ID && record.Request.Title == request.Title
	}
	if err != nil || !found {
		t.Fatalf("the person's list: %+v %v", page, err)
	}
	answer, err := person.AnswerChoiceContext(ctx, pending.ID, "jpeg")
	if err != nil || answer.Outcome != asksapi.ChoiceDecisionOutcomeAnswered {
		t.Fatalf("answer: %+v %v", answer, err)
	}
	read := func(app *asksclient.ChoiceClient) {
		t.Helper()
		got, err := app.ObserveContext(ctx, request.RequestRef, 0)
		if err != nil || got.Outcome != asksapi.ChoiceOutcomeAnswered || got.Answer == nil || got.Answer.Option != "jpeg" {
			t.Fatalf("the app reads %+v %v", got, err)
		}
	}
	read(app)

	stop()
	startRevokeRuntime(t, options)
	again, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksApplicationV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	read(again)
}
