//go:build windows

package main

import (
	"slices"
	"strings"
	"testing"
)

// The owner's installed 0.8.1, 2026-11-28: "tell claude you are ready to go
// through experience" took OpenCode six calls while two Claude chats were
// live. This replays its calls through the actual gateway, runtime, registry
// and Messages store, and holds the end state of architect ruling
// 2026-11-28 (decisions/RULING-2026-11-28-receiver-choice.md):
//   - its call 2, send with to and context and no idempotency_key, is sent:
//     OA mints the key;
//   - its call 4, send with receiver alone, answers ambiguous_receiver whose
//     steps lead straight to a send with receiver, body and context;
//   - a refused send's step names a form that is then sent;
//   - a chat title with a non-ASCII character reaches the sender unchanged.
func TestMessagesTellClaudeFromOpenCode(t *testing.T) {
	const architect = "OpenAbstractions architect (fork) · 12:03"
	rig := newChooseChatRig(t, "oa-opencode-integration", "Open Abstractions", architect)
	exchanged, other := rig.chats[0], rig.chats[1]
	if !strings.Contains(rig.instructions, chooseChatInstructions) || !strings.Contains(rig.instructions, "take context only from a choice") || strings.Contains(rig.instructions, "omit context") || strings.Contains(rig.instructions, "Prepare with its title") || strings.Contains(rig.instructions, "newest opened") {
		t.Fatal("gateway instructions", rig.instructions)
	}

	// Minutes earlier this OpenCode chat messaged "Open Abstractions".
	earlier, _ := rig.send(map[string]any{"receiver": "Claude", "context": exchanged.context, "kind": "note", "body": "Starting the review."})
	if earlier["outcome"] != "sent" || earlier["context"] != exchanged.context {
		t.Fatal("earlier note", earlier)
	}

	// Call 1: Prepare by program name lists both chats with their titles.
	body := "you are ready to go through experience"
	prepared, _ := rig.call("oa_messages_prepare", map[string]any{"receiver": "Claude", "kind": "note", "body": body})
	if prepared["outcome"] != "ambiguous_receiver" {
		t.Fatal("prepare by program name", prepared)
	}
	choices, _ := prepared["choices"].([]any)
	titles := map[string]any{}
	var hinted any
	for _, choice := range choices {
		row, _ := choice.(map[string]any)
		titles[row["Context"].(string)] = row["ChatTitle"]
		if hints, _ := row["Hints"].([]any); slices.Equal(hints, []any{"last_exchanged"}) {
			hinted = row["Context"]
		}
	}
	if len(choices) != 2 || titles[exchanged.context] != "Open Abstractions" || titles[other.context] != architect || hinted != exchanged.context {
		t.Fatal("choices, titles and the last_exchanged hint", prepared)
	}
	guidance, _ := prepared["guidance"].(string)
	if !strings.Contains(guidance, `"`+architect+`"`) || !strings.Contains(guidance, "call oa_messages_send with the same receiver and body plus that choice's context") {
		t.Fatal("prepare guidance", guidance)
	}

	// Call 2: the prepared form without idempotency_key or expiry is sent.
	sent, text := rig.send(map[string]any{"to": "app:" + routingClaude, "context": exchanged.context, "kind": "note", "body": body})
	if sent["outcome"] != "sent" || sent["context"] != exchanged.context || !strings.Contains(text, `"Open Abstractions"`) {
		t.Fatal("send with to and context and no key", sent, text)
	}
	delivered := rig.inbox(exchanged)
	if len(delivered) != 2 || delivered[1].Body != body || rig.storedKey(delivered[1]) == "" {
		t.Fatal("the keyless send was not delivered once under a minted key", delivered)
	}
	// A second keyless send of the same words is a new message.
	again, _ := rig.send(map[string]any{"to": "app:" + routingClaude, "context": exchanged.context, "kind": "note", "body": body})
	if again["outcome"] != "sent" || len(rig.inbox(exchanged)) != 3 {
		t.Fatal("a repeated keyless send", again)
	}

	// Call 4: receiver alone with two live chats sends nothing, and its steps
	// lead to the send that follows.
	follow := "the review checklist is ready"
	ambiguous, text := rig.send(map[string]any{"receiver": "Claude", "kind": "note", "body": follow})
	if ambiguous["outcome"] != "ambiguous_receiver" || len(rig.inbox(other)) != 0 {
		t.Fatal("receiver alone with two live chats", ambiguous)
	}
	steps := text + " " + ambiguous["guidance"].(string) + " " + ambiguous["next"].(string)
	for _, word := range []string{"idempotency_key", "oa_messages_prepare", "with to", "receiver and body alone"} {
		if strings.Contains(steps, word) {
			t.Fatalf("ambiguous step names %q: %s", word, steps)
		}
	}
	if !strings.Contains(ambiguous["next"].(string), "Call oa_messages_send again with the same receiver, body and kind plus the chosen choice's context.") {
		t.Fatal("ambiguous next", ambiguous["next"])
	}
	chosen, text := rig.send(map[string]any{"receiver": "Claude", "kind": "note", "body": follow, "context": other.context})
	if chosen["outcome"] != "sent" || chosen["chat_title"] != architect || !strings.Contains(text, architect) {
		t.Fatal("send with the chosen context", chosen, text)
	}
	if got := rig.inbox(other); len(got) != 1 || got[0].Body != follow {
		t.Fatal("chosen chat inbox", got)
	}

	// A refused prepared form names a form that is then sent.
	refused, text := rig.send(map[string]any{"to": "app:" + routingClaude, "context": other.context, "kind": "note", "body": "late", "idempotency_key": "caller-key"})
	if refused["outcome"] != "invalid" || !strings.Contains(text, "or call it with receiver, body and any context you chose") || strings.Contains(text, "receiver and body alone") {
		t.Fatal("invalid send step", refused, text)
	}
	stepped, _ := rig.send(map[string]any{"receiver": "Claude", "context": other.context, "kind": "note", "body": "late", "idempotency_key": "caller-key"})
	if stepped["outcome"] != "sent" {
		t.Fatal("the step's form", stepped)
	}
	if got := rig.inbox(other); len(got) != 2 || rig.storedKey(got[1]) != "caller-key" {
		t.Fatal("a caller's key keeps its meaning", got)
	}
}
