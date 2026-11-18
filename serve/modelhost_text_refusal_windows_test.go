//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// A running model host reads stored chat text only for a request the
// runtime relayed to it that names the text and has not ended. Called
// directly, as its runtime, with the lists of a chat no request named and
// with the lists of a chat that has ended, it gets none of their text.
func TestModelHostRefusesTextNoRunningRequestNames(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("the model host proof needs native Program proof, which this platform's transport does not give")
	}
	host := stageLongChatModelHost(t)
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	host.declare(t, options.endpoint, "", runtimeExpectation(t))
	self := testProgram(t)
	setCompleteRule(t, options.endpoint, identity.NormalizeSubjectProgram(self), modelHostName, true)
	chat, store := (&pairedSide{name: "local", options: options}).pairedChatStore(t)

	long := func(tag string) []wire.ChatMessage {
		// The stand-in engine answers with the count and hash of the text it
		// received when the system message asks for it.
		messages := []wire.ChatMessage{{Role: wire.RoleSystem, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "FAKE_DIGEST helper"}}}}
		for i := range 1024 {
			role := wire.RoleUser
			if i%2 == 1 {
				role = wire.RoleAssistant
			}
			messages = append(messages, wire.ChatMessage{Role: role, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: fmt.Sprintf("%s %d ", tag, i) + strings.Repeat("x", 2040)}}})
		}
		return messages
	}
	want := func(messages []wire.ChatMessage) string {
		sum := sha256.New()
		for _, m := range messages {
			for _, p := range m.Parts {
				sum.Write([]byte(p.Text))
			}
		}
		return fmt.Sprintf("messages:%d text:sha256:%s", len(messages), hex.EncodeToString(sum.Sum(nil)))
	}
	ctx, cancel := pairedWait(t)
	defer cancel()

	// A chat stored and never started: no request names its lists.
	unnamed, err := inferenceclient.PrepareChatV4(ctx, pairedRequest(t, chat, long("unnamed")), store)
	if err != nil || len(unnamed.Content.MessageLists) == 0 {
		t.Fatalf("prepare: %d lists, %v", len(unnamed.Content.MessageLists), err)
	}
	// A chat that runs through the runtime to the model host and ends.
	endedMessages := long("ended")
	if reply := pairedTurn(t, chat, endedMessages); reply.Result.Outcome != wire.ChatResultOutcomeCompleted || !strings.Contains(reply.Text, want(endedMessages)) {
		t.Fatalf("the relayed chat: %+v %q", reply.Result, reply.Text)
	}
	ended, err := inferenceclient.PrepareChatV4(ctx, pairedRequest(t, chat, endedMessages), store)
	if err != nil || len(ended.Content.MessageLists) == 0 {
		t.Fatalf("prepare again: %d lists, %v", len(ended.Content.MessageLists), err)
	}

	endpoint, err := runtimeRouterEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).Hosts(true)
	if err != nil {
		t.Fatal(err)
	}
	base := ""
	for _, h := range hosts.Hosts {
		if h.Host == modelHostName {
			base = h.Base
		}
	}
	if base == "" {
		t.Fatalf("no model host row in %+v", hosts.Hosts)
	}
	who, _, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	direct := wire.NewChatV4Client(listen.FrameClient{Endpoint: base, Timeout: time.Until(deadline), Server: &listen.ServerExpectation{Principal: who, Program: host.program}})
	window, err := direct.GetHistoryWindow()
	if err != nil || window.Window == nil {
		t.Fatalf("the model host's history window: %+v %v", window, err)
	}
	for i, request := range []struct {
		name    string
		request wire.RequestV4
	}{{"a chat no request named", unnamed}, {"an ended chat", ended}} {
		request.request.Identity = acceptance.RequestIdentity{Key: fmt.Sprintf("direct-%d", i), HistoryEpoch: window.Window.HistoryEpoch}
		admission, err := direct.Start(request.request)
		if err != nil {
			t.Fatalf("%s: start: %v", request.name, err)
		}
		if admission.Outcome != wire.ChatStartOutcomeInvalid || !strings.HasPrefix(admission.Reason, "content:unknown") {
			t.Fatalf("%s: the model host admitted text no running request names: %+v", request.name, admission)
		}
	}
}
