//go:build windows

// Command oa-agent-check is the Sandbox install check's stand-in for the
// agent apps (release/sandbox_agent_connect.ps1). It starts each installed
// integration helper as its agent app does, a stdio MCP child with the app's
// chat environment, opens one chat on each, and sends one message from each
// chat to the other agent. It writes what each call answered as JSON.
//
//	oa-agent-check <work folder> <helper> <helper> <out.json> [third helper]
//
// The helper's installed integration manifest names the agent and its facts.
// With a third helper, the first peer sends one message to that helper; the
// stand-in reads it from its inbox as that agent and replies from there, and
// the peer's inbox receives the reply. The third helper then sends a new
// message to the peer, which its inbox receives.
//
// The person's answers to the questions these calls raise come from the
// install check, which presses the popups' buttons.
package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// agentResult is one agent's chat and send as the stand-in saw them.
type agentResult struct {
	Agent    string   `json:"agent"`
	Helper   string   `json:"helper"`
	Bound    bool     `json:"bound"`
	Inbox    bool     `json:"inbox"`
	Receiver string   `json:"receiver"`
	Outcome  string   `json:"outcome"`
	Accepted bool     `json:"accepted"`
	Received bool     `json:"received"`
	Message  string   `json:"message,omitempty"`
	Asked    bool     `json:"asked_access"`
	Text     string   `json:"text"`
	Error    string   `json:"error,omitempty"`
	Tools    []string `json:"tools,omitempty"`
	// StartTool is the start call the chat was opened with, and StartFrom
	// the placed host piece it was read from, or why the generic call was
	// used.
	StartTool string `json:"start_tool"`
	StartFrom string `json:"start_from"`
	// Context is the chat the start call bound, as its answer names it.
	Context string `json:"context,omitempty"`
}

const chatStateSchema = "oa-agent-check-chats@1"

// chatEntry keeps one opened chat across an update: the before part writes
// the chat identity and stand-in session folder, and the after part reopens
// the same chat without a new session.
type chatEntry struct {
	Agent  string `json:"agent"`
	Helper string `json:"helper"`
	ChatID string `json:"chat_id"`
	Home   string `json:"home"`
	Thread string `json:"thread"`
}

type chatState struct {
	Schema string      `json:"schema"`
	Chats  []chatEntry `json:"chats"`
	// Waiting is the body the first part sent to the second helper's chat
	// and left unread there, for the second part to find delivered once.
	Waiting string `json:"waiting,omitempty"`
}

// waitingResult is the message left unread across an update: the first
// part sends it, the second part counts how often the inbox delivers it.
type waitingResult struct {
	Body       string `json:"body"`
	Accepted   bool   `json:"accepted,omitempty"`
	Deliveries int    `json:"deliveries"`
	Error      string `json:"error,omitempty"`
}

// peerRoundResult is the round trip between the third helper and its peer.
type peerRoundResult struct {
	Agent         string   `json:"agent,omitempty"`
	Peer          string   `json:"peer"`
	Helper        string   `json:"helper"`
	Bound         bool     `json:"bound"`
	Inbox         bool     `json:"inbox"`
	Sent          string   `json:"sent_outcome"`
	Accepted      bool     `json:"accepted"`
	Received      bool     `json:"received"`
	Replied       bool     `json:"replied"`
	ReplyReceived bool     `json:"reply_received"`
	OwnSent       string   `json:"own_sent_outcome"`
	OwnAccepted   bool     `json:"own_accepted"`
	OwnReceived   bool     `json:"own_received"`
	Text          string   `json:"text"`
	Error         string   `json:"error,omitempty"`
	Tools         []string `json:"tools,omitempty"`
	StartTool     string   `json:"start_tool"`
	StartFrom     string   `json:"start_from"`
}

// integrationFacts are the agent's name and its facts read from the
// installed integration's manifest beside the helper.
type integrationFacts struct {
	Name string
	Slug string
}

func readFacts(helper string) (integrationFacts, error) {
	base := strings.TrimSuffix(helper, filepath.Ext(helper))
	manifestPath := base + ".panel-manifest.json"
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return integrationFacts{}, fmt.Errorf("read integration manifest %s: %w", manifestPath, err)
	}
	var manifest struct {
		Name      string         `json:"name"`
		Title     string         `json:"title"`
		AgentHost map[string]any `json:"agent_host"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return integrationFacts{}, fmt.Errorf("read integration manifest %s: %w", manifestPath, err)
	}
	if manifest.Name == "" || len(manifest.AgentHost) == 0 {
		return integrationFacts{}, fmt.Errorf("integration manifest %s names no agent or its host facts", manifestPath)
	}
	slug := strings.ToLower(manifest.Name)
	slug = strings.TrimPrefix(slug, "oa-")
	slug = strings.TrimSuffix(slug, "-integration")
	if slug == "" {
		return integrationFacts{}, fmt.Errorf("integration manifest %s has no agent name", manifestPath)
	}
	return integrationFacts{Name: manifest.Name, Slug: slug}, nil
}

func (f integrationFacts) env(chatID, home, title string) []string {
	prefix := strings.ToUpper(strings.ReplaceAll(f.Slug, "-", "_"))
	return []string{
		prefix + "_CODE_SESSION_ID=" + chatID,
		prefix + "_CODE_ENTRYPOINT=cli",
		prefix + "_HOME=" + home,
		"OA_" + prefix + "_HOST_CHAT_ID=" + chatID,
		"OA_" + prefix + "_HOST_CHAT_TITLE=" + title,
	}
}

// newStandInSession creates the stand-in host's own top-level session journal
// before it starts a helper. Its record cannot qualify a real vendor host.
func newStandInSession(root string, at time.Time) (home, thread string, err error) {
	if !filepath.IsAbs(root) || at.UnixMilli() <= 0 || at.UnixMilli() >= 1<<48 {
		return "", "", errors.New("the stand-in needs an owned work folder and valid creation time")
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return "", "", err
	}
	var timestamp [8]byte
	binary.BigEndian.PutUint64(timestamp[:], uint64(at.UnixMilli()))
	copy(id[:6], timestamp[2:])
	id[6] = id[6]&0x0f | 0x70
	id[8] = id[8]&0x3f | 0x80
	h := hex.EncodeToString(id[:])
	thread = h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]

	if err = os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	home, err = os.MkdirTemp(root, "stand-in-")
	if err != nil {
		return "", "", err
	}
	day := at.Local()
	folder := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", "", err
	}
	line, err := json.Marshal(map[string]any{"type": "session_meta",
		"payload": map[string]string{"id": thread, "source": "oa-journey-stand-in"}})
	if err != nil {
		return "", "", err
	}
	name := "rollout-" + day.Format("2006-01-02T15-04-05") + "-" + thread + ".jsonl"
	if err := os.WriteFile(filepath.Join(folder, name), append(line, '\n'), 0o600); err != nil {
		return "", "", err
	}
	return home, thread, nil
}

type session struct {
	*mcp.ClientSession
	meta  mcp.Meta
	agent string
	facts integrationFacts
	start string
}

func main() {
	args := os.Args[1:]
	if len(args) == 2 && args[0] == "-hold-orders" {
		for n := 1; ; n++ {
			verb := nextOrder(args[1], n)
			if verb == "" {
				return
			}
			fmt.Printf("%d %s\n", n, verb)
		}
	}
	if len(args) > 0 && args[0] == "-hold" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		// A kept-open chat started by a host app carries no deadline variable;
		// it then lives as long as one package update may take.
		deadline, err := time.Parse(time.RFC3339Nano, os.Getenv("OA_AGENT_CHECK_DEADLINE"))
		if err != nil {
			deadline = time.Now().Add(holdLifetime)
		}
		ctx, cancel := context.WithDeadline(ctx, deadline)
		code := runHold(ctx, args[1:])
		cancel()
		os.Exit(code)
	}
	part, chats := "", ""
	if len(args) >= 4 && args[0] == "-part" {
		part, chats = args[1], args[3]
		args = args[4:]
	}
	if (part != "" && part != "first" && part != "second") || (part != "" && chats == "") ||
		(len(args) != 4 && len(args) != 5) || !filepath.IsAbs(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: oa-agent-check [-part first|second -chats FILE] <work folder> <helper> <helper> <out.json> [third helper]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	deadline, err := time.Parse(time.RFC3339Nano, os.Getenv("OA_AGENT_CHECK_DEADLINE"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "OA_AGENT_CHECK_DEADLINE must hold the caller's deadline in RFC 3339:", err)
		os.Exit(2)
	}
	// The stand-in finishes before its caller's deadline, leaving the
	// caller a tenth of its time to read the result.
	ctx, cancel := context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
	defer cancel()
	work, out := args[0], args[3]
	helpers := []string{args[1], args[2]}
	facts := make([]integrationFacts, len(helpers))
	for i, helper := range helpers {
		if helper == "" {
			continue
		}
		loaded, err := readFacts(helper)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		facts[i] = loaded
	}
	var saved []chatEntry
	var waitingBody string
	if part == "second" {
		raw, err := os.ReadFile(chats)
		if err != nil {
			fmt.Fprintln(os.Stderr, "read saved chats:", err)
			os.Exit(1)
		}
		var state chatState
		if err := json.Unmarshal(raw, &state); err != nil || state.Schema != chatStateSchema {
			fmt.Fprintln(os.Stderr, "saved chats have the wrong schema")
			os.Exit(1)
		}
		saved = state.Chats
		waitingBody = state.Waiting
	}
	results := make([]*agentResult, len(helpers))
	entries := make([]chatEntry, len(helpers))
	for i := range helpers {
		results[i] = &agentResult{Agent: facts[i].Slug, Helper: helpers[i]}
		if helpers[0] == "" || helpers[1] == "" {
			results[i].Receiver = ""
		} else {
			results[i].Receiver = facts[1-i].Slug
		}
		if results[i].Helper == "" {
			results[i].Error = "left out: no host app"
		}
	}
	sessions := make([]*session, len(results))
	// Both chats open at once, so each gets the same share of the caller's time.
	var opening sync.WaitGroup
	for i, r := range results {
		if r.Helper == "" {
			continue
		}
		var keep *chatEntry
		if part == "second" {
			for j := range saved {
				if saved[j].Agent == r.Agent {
					keep = &saved[j]
					break
				}
			}
			if keep == nil || keep.ChatID == "" || keep.Home == "" || keep.Thread == "" {
				r.Error = "no saved chat for " + r.Agent
				continue
			}
		}
		opening.Add(1)
		go func() {
			defer opening.Done()
			s, entry, err := openChat(ctx, work, r, facts[i], keep)
			if err != nil {
				r.Error = err.Error()
			}
			entries[i] = entry
			sessions[i] = s
		}()
	}
	opening.Wait()
	for _, s := range sessions {
		if s != nil {
			defer s.Close()
		}
	}
	saveChats := func(waiting string) {
		state := chatState{Schema: chatStateSchema, Chats: entries, Waiting: waiting}
		data, _ := json.MarshalIndent(state, "", "  ")
		if err := os.WriteFile(chats, data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if part == "first" {
		saveChats("")
	}
	var waiting *waitingResult
	if part == "second" && waitingBody != "" {
		waiting = &waitingResult{Body: waitingBody}
		if sessions[1] == nil || !results[1].Inbox {
			waiting.Error = "the second chat did not reopen"
		} else {
			waiting.Deliveries = deliveries(ctx, sessions[1], waitingBody)
		}
	}
	allowAccess := part != "second"
	for i, r := range results {
		if sessions[i] != nil && r.Inbox && r.Receiver != "" {
			send(ctx, sessions[i], r, allowAccess, part)
		}
	}
	if part != "" {
		for i, r := range results {
			if sessions[i] == nil || !r.Inbox || r.Receiver == "" || results[1-i].Message == "" {
				continue
			}
			id, text := receive(ctx, sessions[i], results[1-i].Message)
			r.Received = id != ""
			if text != "" {
				r.Text = text
			}
		}
	}
	if part == "first" && sessions[0] != nil && sessions[1] != nil && results[0].Inbox && results[1].Inbox && results[0].Receiver != "" {
		// One more message to the second chat, which nobody reads before the update.
		left := &agentResult{Agent: results[0].Agent, Receiver: results[0].Receiver}
		body := "Install check: waiting across the update for " + left.Receiver + " " + newID()[:8]
		sendBody(ctx, sessions[0], left, body, true, part+"-waiting", "")
		waiting = &waitingResult{Body: body, Accepted: left.Accepted, Error: left.Error}
		if left.Accepted {
			saveChats(body)
		}
	}
	var round *peerRoundResult
	if len(args) == 5 && part != "second" {
		thirdFacts, err := readFacts(args[4])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		peer := -1
		for _, i := range []int{1, 0} {
			if sessions[i] != nil && results[i].Inbox {
				peer = i
				break
			}
		}
		if peer >= 0 {
			round = thirdRound(ctx, work, args[4], thirdFacts, results[peer].Agent, sessions[peer])
		} else {
			round = &peerRoundResult{Agent: thirdFacts.Slug, Helper: args[4], Error: "neither peer inbox opened"}
		}
	}
	output := map[string]any{"agents": results, "part": part}
	if waiting != nil {
		output["waiting"] = waiting
	}
	if round != nil {
		output[round.Agent] = round
	}
	data, _ := json.MarshalIndent(output, "", "  ")
	if err := os.WriteFile(out, data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for i, r := range results {
		if r.Helper == "" || r.Receiver == "" && sessions[i] != nil && r.Inbox {
			continue
		}
		if !r.Accepted || part != "" && r.Receiver != "" && !r.Received {
			os.Exit(1)
		}
	}
	if round != nil && (!round.ReplyReceived || !round.OwnReceived) {
		os.Exit(1)
	}
}

// thirdRound opens a chat on the third helper, as its agent app does, has the
// peer send to it, reads the message from its inbox, replies from there and
// waits for the reply in the peer's inbox; then the third helper sends a new
// message to the peer and the peer's inbox receives it.
func thirdRound(ctx context.Context, work, helper string, facts integrationFacts, peerName string, peer *session) *peerRoundResult {
	o := &peerRoundResult{Agent: facts.Slug, Peer: peerName, Helper: helper}
	cmd := exec.Command(helper)
	chatID := newID()
	home, thread, err := newStandInSession(filepath.Join(work, facts.Slug), time.Now())
	if err != nil {
		o.Error = err.Error()
		return o
	}
	cmd.Env = append(os.Environ(), facts.env(chatID, home, "Install check")...)
	if f, err := os.Create(filepath.Join(work, facts.Slug+".stderr.log")); err == nil {
		cmd.Stderr = f
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: facts.Slug, Version: "install-check"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		o.Error = err.Error()
		return o
	}
	s := &session{ClientSession: cs, agent: facts.Slug, facts: facts, meta: mcp.Meta{"threadId": thread}}
	defer s.Close()
	o.Tools = listTools(ctx, cs, facts.Slug)
	s.start, o.StartTool, o.StartFrom = withTool(placedStartTool(facts.Slug, o.Tools))
	if _, err := gateway.DiscloseAll(ctx, cs); err != nil {
		o.Error = err.Error()
		return o
	}
	for !o.Bound && ctx.Err() == nil {
		text, _, err := s.call(ctx, s.start, map[string]any{})
		o.Text, o.Bound = firstNonEmpty(text, errString(err)), err == nil && strings.Contains(text, `"observed"`)
		if !o.Bound {
			pause(ctx)
		}
	}
	for !o.Inbox && o.Bound && ctx.Err() == nil {
		text, out, err := s.call(ctx, "oa_messages_inbox_open", map[string]any{})
		o.Text, o.Inbox = firstNonEmpty(text, errString(err)), err == nil && out["outcome"] == "opened"
		if !o.Inbox {
			pause(ctx)
		}
	}
	if !o.Inbox {
		return o
	}
	body := "Install check: hello " + facts.Slug + " from " + peerName + " " + newID()[:8]
	r := &agentResult{Agent: peerName, Receiver: facts.Slug, Message: body}
	sendBody(ctx, peer, r, body, true, "", "")
	o.Sent, o.Accepted, o.Text = r.Outcome, r.Accepted, r.Text
	if !o.Accepted {
		return o
	}
	id, text := receive(ctx, s, body)
	o.Received, o.Text = id != "", text
	if !o.Received {
		return o
	}
	reply := "Install check: " + facts.Slug + " replies " + newID()[:8]
	text, out, err := s.call(ctx, "oa_messages_reply", map[string]any{"message_id": id, "body": reply})
	o.Text, o.Replied = firstNonEmpty(text, errString(err)), err == nil && out["outcome"] == "sent"
	if !o.Replied {
		return o
	}
	got, text := receive(ctx, peer, reply)
	o.ReplyReceived, o.Text = got != "", text
	if !o.ReplyReceived {
		return o
	}
	own := "Install check: " + facts.Slug + " asks " + peerName + " " + newID()[:8]
	sent := &agentResult{Agent: facts.Slug, Receiver: peerName, Message: own}
	sendBody(ctx, s, sent, own, true, "", "")
	o.OwnSent, o.OwnAccepted, o.Text = sent.Outcome, sent.Accepted, sent.Text
	if !o.OwnAccepted {
		return o
	}
	got, text = receive(ctx, peer, own)
	o.OwnReceived, o.Text = got != "", text
	return o
}

// withTool repeats the tool so one assignment sets the session's call and
// the result's fields.
func withTool(tool, from string) (string, string, string) { return tool, tool, from }

// receive waits on s's inbox until a message carrying body arrives and
// returns its ID with the last page text.
func receive(ctx context.Context, s *session, body string) (string, string) {
	ctx, stop := stepContext(ctx)
	defer stop()
	var seen string
	args := map[string]any{"wait_ms": 5000}
	for ctx.Err() == nil {
		text, out, err := s.call(ctx, "oa_messages_wait", args)
		if err != nil {
			return "", err.Error()
		}
		seen = text
		if id := messageID(out, body); id != "" {
			return id, text
		}
		args = map[string]any{"wait_ms": 5000}
		if after, ok := out["cursor"].(string); ok && after != "" {
			args["after"] = after
		}
	}
	return "", seen
}

// deliveries waits on s's inbox until a message carrying body arrives,
// reads one more page after it, and counts the messages carrying body.
func deliveries(ctx context.Context, s *session, body string) int {
	ctx, stop := stepContext(ctx)
	defer stop()
	count, found := 0, false
	args := map[string]any{"wait_ms": 5000}
	for ctx.Err() == nil {
		_, out, err := s.call(ctx, "oa_messages_wait", args)
		if err != nil {
			return count
		}
		count += countBody(out, body)
		args = map[string]any{"wait_ms": 5000}
		after, _ := out["cursor"].(string)
		if after != "" {
			args["after"] = after
		}
		if found || (count > 0 && after == "") {
			return count
		}
		found = count > 0
	}
	return count
}

// countBody counts the messages in v whose body is body.
func countBody(v any, body string) int {
	n := 0
	switch t := v.(type) {
	case map[string]any:
		b, _ := t["body"].(string)
		if b == "" {
			b, _ = t["Body"].(string)
		}
		if b == body {
			return 1
		}
		for _, x := range t {
			n += countBody(x, body)
		}
	case []any:
		for _, x := range t {
			n += countBody(x, body)
		}
	}
	return n
}

// messageID is the ID of the message in v whose body is body.
func messageID(v any, body string) string {
	switch t := v.(type) {
	case map[string]any:
		b, _ := t["body"].(string)
		if b == "" {
			b, _ = t["Body"].(string)
		}
		if b == body {
			for _, holder := range []any{t["header"], t["Header"], t} {
				if h, ok := holder.(map[string]any); ok {
					for _, key := range []string{"MessageID", "message_id"} {
						if id, _ := h[key].(string); id != "" {
							return id
						}
					}
				}
			}
		}
		for _, x := range t {
			if id := messageID(x, body); id != "" {
				return id
			}
		}
	case []any:
		for _, x := range t {
			if id := messageID(x, body); id != "" {
				return id
			}
		}
	}
	return ""
}

// openChat starts r's helper with its agent app's chat environment, binds
// the chat and opens its inbox.
func openChat(ctx context.Context, work string, r *agentResult, facts integrationFacts, saved *chatEntry) (*session, chatEntry, error) {
	cmd := exec.Command(r.Helper)
	entry := chatEntry{Agent: r.Agent, Helper: r.Helper}
	if saved != nil {
		entry.ChatID, entry.Home, entry.Thread = saved.ChatID, saved.Home, saved.Thread
		if info, err := os.Stat(entry.Home); err != nil || !info.IsDir() {
			return nil, entry, fmt.Errorf("prepare the %s saved chat: %w", r.Agent, err)
		}
	} else {
		entry.ChatID = newID()
		home, thread, err := newStandInSession(filepath.Join(work, r.Agent), time.Now())
		if err != nil {
			return nil, entry, fmt.Errorf("prepare the %s stand-in session: %w", r.Agent, err)
		}
		entry.Home, entry.Thread = home, thread
	}
	cmd.Env = append(os.Environ(), facts.env(entry.ChatID, entry.Home, "Install check")...)
	if f, err := os.Create(filepath.Join(work, r.Agent+".stderr.log")); err == nil {
		cmd.Stderr = f
	}
	s := &session{agent: r.Agent, facts: facts, meta: mcp.Meta{"threadId": entry.Thread}}
	client := mcp.NewClient(&mcp.Implementation{Name: r.Agent, Version: "install-check"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, entry, fmt.Errorf("start %s: %w", r.Helper, err)
	}
	s.ClientSession = cs
	r.Tools = listTools(ctx, cs, r.Agent)
	s.start, r.StartTool, r.StartFrom = withTool(placedStartTool(r.Agent, r.Tools))
	if _, err := gateway.DiscloseAll(ctx, cs); err != nil {
		return s, entry, fmt.Errorf("list tools: %w", err)
	}
	bind, stopBind := stepContext(ctx)
	defer stopBind()
	for !r.Bound && bind.Err() == nil {
		text, out, err := s.call(bind, s.start, map[string]any{})
		r.Text = firstNonEmpty(text, errString(err))
		r.Bound = err == nil && strings.Contains(text, `"observed"`)
		if r.Bound {
			r.Context, _ = out["context"].(string)
		}
		if !r.Bound {
			pause(bind)
		}
	}
	inbox, stopInbox := stepContext(ctx)
	defer stopInbox()
	for !r.Inbox && r.Bound && inbox.Err() == nil {
		text, out, err := s.call(inbox, "oa_messages_inbox_open", map[string]any{})
		r.Text = firstNonEmpty(text, errString(err))
		r.Inbox = err == nil && out["outcome"] == "opened"
		if !r.Inbox {
			pause(inbox)
		}
	}
	return s, entry, nil
}

// send is the chat's one message to r.Receiver. A send that waits for the
// person's permission asks for access once; the install check answers the
// popup and the send repeats. The after part passes allowAccess false: a
// permission question there is recorded and never requested.
func send(ctx context.Context, s *session, r *agentResult, allowAccess bool, part string) {
	r.Message = "Install check: hello from " + r.Agent + " " + newID()[:8]
	sendBody(ctx, s, r, r.Message, allowAccess, part, "")
}

// sendBody sends body to r.Receiver. meant is the context of the chat the
// sender means, or "" when it has none in mind.
func sendBody(ctx context.Context, s *session, r *agentResult, body string, allowAccess bool, part, meant string) {
	args := map[string]any{"receiver": r.Receiver, "body": body, "idempotency_key": "install-check-" + part + "-" + r.Agent + "-" + r.Receiver + "-" + newID()}
	ctx, stop := stepContext(ctx)
	defer stop()
	for ctx.Err() == nil {
		text, out, err := s.call(ctx, "oa_messages_send", args)
		r.Text = firstNonEmpty(text, errString(err))
		r.Outcome, _ = out["outcome"].(string)
		if err == nil && r.Outcome == "sent" {
			r.Accepted = true
			return
		}
		// A receiver the runtime does not name (an app turned off) is the final answer to this send.
		if err == nil && r.Outcome == "not_found" {
			return
		}
		// With several known chats the receiver needs one named: the chat the
		// sender means, which the choices list, or the first choice of the
		// receiver's program.
		if r.Outcome == "chat_required" {
			chosen := chosenContext(out, r.Receiver, meant)
			if meant != "" && chosen != meant {
				r.Error = "the choices leave out the chat " + meant
				return
			}
			if chosen != "" && args["context"] != chosen {
				args["context"] = chosen
				continue
			}
		}
		waiting, _ := out["awaiting_permission"].(bool)
		if (waiting || r.Outcome == "forbidden") && !allowAccess {
			r.Asked = true
			return
		}
		if (waiting || r.Outcome == "forbidden") && !r.Asked {
			r.Asked = true
			_, _, _ = s.call(ctx, "oa_messages_request_access", map[string]any{"receiver": r.Receiver, "idempotency_key": "install-check-access-" + r.Agent})
		}
		pause(ctx)
	}
}

// chosenContext is the context of the first chat_required choice whose
// program is the receiver's app, or of the first choice when none names it.
// The choice whose context is meant comes before both.
func chosenContext(out map[string]any, receiver, meant string) string {
	choices, _ := out["choices"].([]any)
	first, named := "", ""
	for _, c := range choices {
		m, _ := c.(map[string]any)
		context, _ := m["Context"].(string)
		if context == "" {
			continue
		}
		if first == "" {
			first = context
		}
		if context == meant {
			return context
		}
		if program, _ := m["Program"].(string); program == "app:"+receiver && named == "" {
			named = context
		}
	}
	return firstNonEmpty(named, first)
}

func (s *session) call(ctx context.Context, name string, args map[string]any) (string, map[string]any, error) {
	began := time.Now()
	fmt.Fprintf(os.Stderr, "%s %s: call %s\n", began.UTC().Format(time.RFC3339Nano), s.agent, name)
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args, Meta: s.meta})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s: %s failed after %s: %v\n", time.Now().UTC().Format(time.RFC3339Nano), s.agent, name, time.Since(began), err)
		return "", nil, err
	}
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	text := strings.Join(parts, "\n")
	fmt.Fprintf(os.Stderr, "%s %s: %s answered after %s: %s\n", time.Now().UTC().Format(time.RFC3339Nano), s.agent, name, time.Since(began), clip(text, 300))
	out := map[string]any{}
	if res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw, &out)
	} else {
		_ = json.Unmarshal([]byte(text), &out)
	}
	if res.IsError {
		return text, out, errors.New(clip(text, 400))
	}
	return text, out, nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// stepShare is the part of the caller's time left that one retried step may
// take, so a step that never succeeds leaves the later steps theirs.
const stepShare = 4

// stepContext bounds one retried step to a stepShare part of the time ctx
// has left.
func stepContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, time.Now().Add(time.Until(deadline)/stepShare))
}

// pause spaces two tries of one step: a hundredth of the time the caller
// has left, or until the caller's context ends.
func pause(ctx context.Context) { pauseShare(ctx, 100) }

// pauseShare waits for the given share of the caller's remaining time.
func pauseShare(ctx context.Context, share int64) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return
	}
	t := time.NewTimer(time.Until(deadline) / time.Duration(share))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// listTools is the helper's tools/list as the stand-in sees it, written to
// standard error and kept in the result.
func listTools(ctx context.Context, cs *mcp.ClientSession, agent string) []string {
	var names []string
	listed, err := cs.ListTools(ctx, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s: tools/list failed: %v\n", time.Now().UTC().Format(time.RFC3339Nano), agent, err)
		return []string{"tools/list failed: " + err.Error()}
	}
	for _, t := range listed.Tools {
		names = append(names, t.Name)
	}
	fmt.Fprintf(os.Stderr, "%s %s: tools/list: %s\n", time.Now().UTC().Format(time.RFC3339Nano), agent, strings.Join(names, ", "))
	return names
}
