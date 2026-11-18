//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The box relay passes a box's own former chat start name and the messages
// tools on to its helper, and refuses another app's chat start and every
// other tool.
func TestBoxRelayAdmitsFormerChatStartOnly(t *testing.T) {
	ctx := t.Context()
	m := newBoxChatHelpers(ctx, nil, nil, nil)
	defer m.Close()
	m.app, _ = genericBoxChats("example-box-app")
	for tool, admitted := range map[string]bool{
		"oa_example-box-app_session_start": true,
		"oa_messages_send":                 true,
		"oa_other_session_start":           false,
		"oa_opencode_session_start":        false,
		"oa_inference_complete":            false,
		"oa_asks_answer":                   false,
	} {
		got := m.call(ctx, msg.BoxChatCall{ChatID: "ses_exact", Tool: tool, Arguments: "{}"})
		forbidden := got.Outcome == msg.BoxChatOutcomeForbidden
		if forbidden == admitted {
			t.Fatalf("%s through the box relay: %+v", tool, got)
		}
	}
}
