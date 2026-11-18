//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A message reads at the level of the chat's own full-tools rule before the
// sender's, as the full-tools request answers: a Never for one chat holds
// there although the sender is allowed, and an Allow for one chat holds
// although the sender is refused.
func TestFullToolsChatRuleDecidesBeforeTheSenders(t *testing.T) {
	for _, tc := range []struct {
		name      string
		chat, app bool
		wantFull  bool
	}{
		{"chat never, sender allowed", false, true, false},
		{"chat allowed, sender never", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fullToolsRuntime(t)
			sent, err := r.sender.Send(r.si, "source", messagesStateRequest(r.f, "order", msg.KindNote))
			if err != nil {
				t.Fatal(err)
			}
			record := r.record(t, sent)
			receiver := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
			policy := r.f.run.f.a.rights.policy
			if err := policy.Set(receiver, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("native-agent", record.Actor.fullToolsChat()), tc.chat); err != nil {
				t.Fatal(err)
			}
			if err := policy.Set(receiver, grants.ApplicationMessageFullToolsAction, "app:native-agent", tc.app); err != nil {
				t.Fatal(err)
			}
			if full := r.level(t, record); full != tc.wantFull {
				t.Fatalf("%s: full level %v", tc.name, full)
			}
		})
	}
}
