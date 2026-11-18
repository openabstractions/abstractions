//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// holdResultLimit bounds the result file of a kept-open chat.
const holdResultLimit = 64 << 20

// holdLifetime bounds a kept-open chat that was given no deadline.
const holdLifetime = 90 * time.Minute

// holdStep is one order carried out over the kept-open chat.
type holdStep struct {
	N        int          `json:"n"`
	Verb     string       `json:"verb"`
	At       string       `json:"at"`
	Seconds  float64      `json:"seconds"`
	Text     string       `json:"text"`
	Error    string       `json:"error,omitempty"`
	Sent     *agentResult `json:"sent,omitempty"`
	Messages []string     `json:"messages,omitempty"`
}

// holdResult is one chat kept open across a package update.
type holdResult struct {
	Agent string       `json:"agent"`
	Stage string       `json:"stage"`
	Open  *agentResult `json:"open"`
	Steps []holdStep   `json:"steps"`
	Chat  *chatEntry   `json:"chat,omitempty"`
}

// orderShare spaces two looks for a new order: this share of the time the
// chat may stay open, 1.5 s of 90 minutes.
const orderShare = 3600

// runHold is "-hold <work> <helper> <out.json> <orders folder> <receiver>":
// the helper starts as a host app starts it, over standard input and output,
// and its chat stays open. Orders are files "<n>.<verb>" in the orders
// folder, carried out in order: "send" sends one message to the receiver
// (to the chat whose context the order file holds, if it holds one),
// "read" reads the inbox, "call" opens the inbox as one tool call, "list",
// "wait" and "reply" use those tools, "picture" makes one picture, "watch" holds
// oa_messages_watch until the chat's messages change, and "end" closes the chat. An optional
// sixth argument names a JSON file {"chat": {...}, "first": n}: the person
// reopens that same chat, and orders continue at number n.
func runHold(ctx context.Context, args []string) int {
	if len(args) != 5 && len(args) != 6 {
		fmt.Fprintln(os.Stderr, "usage: oa-agent-check -hold <work folder> <helper> <out.json> <orders folder> <receiver> [reopen.json]")
		return 2
	}
	work, helper, out, orders, receiver := args[0], args[1], args[2], args[3], args[4]
	var saved *chatEntry
	first := 1
	if len(args) == 6 {
		var reopen struct {
			Chat  chatEntry `json:"chat"`
			First int       `json:"first"`
		}
		raw, err := os.ReadFile(args[5])
		if err == nil {
			err = json.Unmarshal(raw, &reopen)
		}
		if err != nil || reopen.Chat.ChatID == "" || reopen.First < 1 {
			fmt.Fprintln(os.Stderr, "read the chat to reopen:", err)
			return 2
		}
		saved, first = &reopen.Chat, reopen.First
	}
	facts, err := readFacts(helper)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	result := &holdResult{Agent: facts.Slug, Open: &agentResult{Agent: facts.Slug, Helper: helper, Receiver: receiver}}
	write := func(stage string) {
		result.Stage = stage
		raw, _ := json.MarshalIndent(result, "", "  ")
		if err := cas.ReplaceLimit(out, holdResultLimit, raw); err != nil {
			fmt.Fprintln(os.Stderr, "hold result not written:", err)
		}
	}
	if err := os.MkdirAll(filepath.Join(work, facts.Slug), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s, entry, err := openChat(ctx, work, result.Open, facts, saved)
	result.Chat = &entry
	if err != nil {
		result.Open.Error = err.Error()
		write("open failed")
		return 1
	}
	defer s.Close()
	write("open")
	var lastID string
	for n := first; ctx.Err() == nil; {
		verb := nextOrder(orders, n)
		if verb == "" {
			pauseShare(ctx, orderShare)
			continue
		}
		if verb == "end" {
			write("done")
			return 0
		}
		step := holdStep{N: n, Verb: verb, At: time.Now().UTC().Format(time.RFC3339Nano)}
		began := time.Now()
		if verb == "watch" {
			write("watching " + strconv.Itoa(n))
		}
		switch verb {
		case "send":
			step.Sent = &agentResult{Agent: facts.Slug, Helper: helper, Receiver: receiver}
			step.Sent.Message = "Install check: kept-open message from " + facts.Slug + " " + newID()[:8]
			meant, err := os.ReadFile(filepath.Join(orders, strconv.Itoa(n)+".send"))
			if err != nil {
				step.Error = err.Error()
				break
			}
			sendBody(ctx, s, step.Sent, step.Sent.Message, false, "hold", strings.TrimSpace(string(meant)))
			step.Text = step.Sent.Text
		case "read":
			text, out, err := s.call(ctx, "oa_messages_read", map[string]any{})
			step.Text, step.Error = text, errString(err)
			step.Messages = messageBodies(out, text)
			if len(step.Messages) > 0 {
				lastID = messageID(out, step.Messages[len(step.Messages)-1])
			}
		case "access":
			text, _, err := s.call(ctx, "oa_messages_request_access", map[string]any{"receiver": receiver, "idempotency_key": "hold-access-" + facts.Slug})
			step.Text, step.Error = text, errString(err)
		case "list":
			text, _, err := s.call(ctx, "oa_messages_inboxes_list", map[string]any{})
			step.Text, step.Error = text, errString(err)
		case "wait":
			// One wait for its whole limit; a message that arrives meanwhile ends it.
			text, out, err := s.call(ctx, "oa_messages_wait", map[string]any{"wait_ms": holdWaitMS})
			step.Text, step.Error = text, errString(err)
			step.Messages = messageBodies(out, text)
			if len(step.Messages) > 0 {
				lastID = messageID(out, step.Messages[0])
			}
		case "reply":
			step.Sent = &agentResult{Agent: facts.Slug, Helper: helper, Receiver: receiver}
			step.Sent.Message = "Install check: kept-open reply from " + facts.Slug + " " + newID()[:8]
			if lastID == "" {
				step.Error = "no message to answer"
				break
			}
			text, _, err := s.call(ctx, "oa_messages_reply", map[string]any{"message_id": lastID, "body": step.Sent.Message})
			step.Text, step.Error = text, errString(err)
		case "call":
			text, _, err := s.call(ctx, "oa_messages_inbox_open", map[string]any{})
			step.Text, step.Error = text, errString(err)
		case "watch":
			text, err := heldWatch(ctx, s.call)
			step.Text, step.Error = text, errString(err)
		case "picture":
			// One picture through the installed picture model; the order file holds the prompt.
			prompt, _ := os.ReadFile(filepath.Join(orders, strconv.Itoa(n)+".picture"))
			text, _, err := s.call(ctx, "oa_image_generate", map[string]any{"prompt": firstNonEmpty(strings.TrimSpace(string(prompt)), "a red circle on white")})
			step.Text, step.Error = text, errString(err)
		default:
			step.Error = "unknown order " + verb
		}
		step.Seconds = time.Since(began).Seconds()
		result.Steps = append(result.Steps, step)
		write(verb + " " + strconv.Itoa(n))
		n++
	}
	write("deadline")
	return 1
}

// nextOrder is the verb of order n, or "" while it has not been written.
func nextOrder(folder string, n int) string {
	for _, verb := range []string{"send", "read", "call", "access", "list", "wait", "reply", "picture", "watch", "end"} {
		if _, err := os.Stat(filepath.Join(folder, strconv.Itoa(n)+"."+verb)); err == nil {
			return verb
		}
	}
	return ""
}

// messageBodies lists every "body" string in a read answer.
// holdWaitMS is the limit of one "wait" order.
const holdWaitMS = 60000

// holdWatchMS is the limit of one held "watch" order: the longest wait oa_messages_watch takes.
const holdWatchMS = 86_400_000

func messageBodies(out map[string]any, text string) []string {
	var bodies []string
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, x := range t {
				if s, ok := x.(string); ok && k == "body" {
					bodies = append(bodies, s)
				} else {
					walk(x)
				}
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(out)
	if len(bodies) == 0 && strings.Contains(text, "Install check:") {
		bodies = append(bodies, text)
	}
	return bodies
}

// heldWatch holds oa_messages_watch as a real chat holds it: a long watch
// with no revision answers the long watch's current revision at once, and a
// second long watch with that revision waits until the chat's messages change.
func heldWatch(ctx context.Context, call func(context.Context, string, map[string]any) (string, map[string]any, error)) (string, error) {
	_, first, err := call(ctx, "oa_messages_watch", map[string]any{"wait_ms": holdWatchMS})
	if err != nil {
		return "", err
	}
	revision, _ := first["revision"].(string)
	text, _, err := call(ctx, "oa_messages_watch", map[string]any{"revision": revision, "wait_ms": holdWatchMS})
	return text, err
}
