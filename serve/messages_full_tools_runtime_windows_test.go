//go:build windows

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// The promotion through the shipped runtime composition (security review
// 2026-11-28, follow-up 4): the runtime composes messageFullTools over its
// own asks Book; the person's question is listed with the ruling's words; the
// command line, an operator program other than the Panel, cannot answer it
// (ASK-O17), and no responder sees it (PersonOnly); the Panel's Allow, the
// person's click, allows that one thread for 24 hours.
func TestMessagesFullToolsThroughTheRuntimeOnlyThePanelAllows(t *testing.T) {
	composed := make(chan *applicationsHost, 1)
	var state string
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {
		if stateDir == state {
			composed <- h
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	g := &changeGate{}
	g.options = gatedRuntimeWith(t, func(o *runtimeFlags) {
		state = o.stateDir
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return g.panel.Load() }
		}
	})
	var h *applicationsHost
	select {
	case h = <-composed:
	default:
		t.Fatal("the runtime composed no applications host")
	}
	full := h.messageFullTools
	if full == nil {
		t.Fatal("the runtime composed no promotion record")
	}
	thread := messageFullToolsThread{Account: probeSelf().Account, Program: "claude.exe", Application: "oa-claude-integration", Context: "chat-claude",
		Sender: "app:oa-codex-integration", SenderContext: "chat-codex"}
	words := fullToolsWords
	pending := full.decide(thread, true, words, fullToolsOpen)
	if pending.Outcome != msg.FullToolsOutcomePending || pending.Question != fullToolsQuestion(t, full, thread) {
		t.Fatal("the request", pending)
	}
	id := fullToolsQuestion(t, full, thread)
	question := g.question(t, id)
	if question.Key != "messages.full_tools" || !strings.HasPrefix(question.Text, "Let Codex's messages (chat 'Refactor build') use all of Claude's tools in this conversation (chat 'Release notes')?") || question.Option != "" {
		t.Fatalf("the person's question: %+v", question)
	}

	// The command line is an operator program, not the person.
	var out, diagnostics bytes.Buffer
	err := questionsCommand([]string{"answer", id, "allow", "--endpoint", g.options.endpoint}, &out, &diagnostics)
	if exitCode(err) != exitRefusedCall || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("the command line answered the promotion: %v %s%s", err, out.String(), diagnostics.String())
	}
	if again := g.question(t, id); again.Option != "" {
		t.Fatalf("a refused answer was recorded: %+v", again)
	}
	if got := full.decide(thread, false, words, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
		t.Fatal("a refused answer settled the question", got)
	}

	// The person allows it in the popup.
	if decision := g.asPanel(t, id, "allow"); decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("the person's Allow: %+v", decision)
	}
	fullToolsSettled(t, full, thread)
	got := full.decide(thread, false, words, fullToolsOpen)
	if got.Outcome != msg.FullToolsOutcomeAllowed || time.Until(time.UnixMilli(got.UntilUnixMs)) > 24*time.Hour || time.Until(time.UnixMilli(got.UntilUnixMs)) < 23*time.Hour {
		t.Fatal("the allowed thread", got)
	}
	other := thread
	other.SenderContext = "chat-codex-other"
	if got := full.decide(other, false, words, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("another thread was allowed", got)
	}
}
