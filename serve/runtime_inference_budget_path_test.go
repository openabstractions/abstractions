package main

import (
	"context"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// TestRuntimeInferenceStopsAKeyAtItsDailyBudget starts the runtime with a
// hosted key whose daily budget is the tokens of one answer. The first call
// streams its answer; the next is refused as over budget before it reaches
// the hosted server.
func TestRuntimeInferenceStopsAKeyAtItsDailyBudget(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	upstream := newHostedUpstream(t)
	var transcript strings.Builder
	// The stand-in server's answer uses 5 input and 3 output tokens.
	options, exe := startHostedRuntimeWithBudget(t, upstream.URL+"/api/v1", &transcript, 8)
	setCompleteRule(t, options.endpoint, exe, "openrouter", true)

	call, stop := runtimeTestContext(t, context.Background())
	defer stop()
	deadline, _ := call.Deadline()
	resolver := resolution.NewUnverifiedClient(options.endpoint, time.Until(deadline))
	result, err := resolver.Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Guarantees: []string{inference.GuaranteeHosted}, Scope: fwire.ScopeRemote})
	if err != nil || result.Status != fwire.ResolutionStatusResolved {
		t.Fatalf("resolve chat@1: %+v %v", result, err)
	}
	bound, err := resolution.BindLocal(call, *result.Reference, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := iwire.NewChatClient(bound.WithDefaults(time.Until(deadline), 1<<20))
	request := iwire.Request{Model: "anthropic/claude-sonnet-5", Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeHostedAllowed}, Credential: "openrouter",
		Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hi"}}}}}

	first, err := chat.Start(request)
	if err != nil || first.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("first call: %+v %v", first, err)
	}
	cursor := int64(0)
	var end *iwire.Reply
	for end == nil {
		page, err := chat.Observe(first.Operation, cursor, 256, 65536, 2000)
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe: %+v %v", page, err)
		}
		for _, d := range page.Deltas {
			if d.End != nil {
				end = d.End
			}
		}
		cursor = page.Next
		if page.AtEnd && end == nil {
			t.Fatalf("the answer ended without an end delta: %+v", page)
		}
	}
	if end.Outcome != iwire.ReplyOutcomeCompleted || end.Usage.Input+end.Usage.Output < 8 {
		t.Fatalf("first answer end %+v", end)
	}
	reached := len(upstream.authorizations())

	second, err := chat.Start(request)
	if err != nil || second.Outcome != iwire.StartOutcomeBudgetExceeded {
		t.Fatalf("call over the daily budget: %+v %v", second, err)
	}
	if got := len(upstream.authorizations()); got != reached {
		t.Fatalf("the refused call reached the hosted server (%d requests, %d before)", got, reached)
	}
}
