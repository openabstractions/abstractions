//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/journeyfixture"
	"golang.org/x/sys/windows"
)

// The agent communication journeys the Sandbox installed check runs against
// the installed runtime and tools (release/install_check.py). The Sandbox has
// no network and no signed-in Claude, Codex or Agent Plug: each agent is the
// shipped gateway main under its fixed helper name, as in J-MSG. The plug
// stand-in is the reference agent plug's test image under the plug
// contract's name (plugImages).
const (
	plugBase   = "contract-plug"
	claudeBase = "oa-claude-integration"
	codexBase  = "oa-codex-integration"
	// loadHelpers is how many helpers one Agent Plug process held on the
	// owner's PC.
	loadHelpers = 13
	// loadWindow is how long J-MSG-LOAD measures the runtime.
	loadWindow = 60 * time.Second
	// loadCPUBound is the runtime's CPU time over loadWindow with
	// loadHelpers helpers connected: 10 % of one core.
	loadCPUBound = 6 * time.Second
	// inboxOpenBound is the p95 inbox-open latency under that load.
	inboxOpenBound = time.Second
	// loadOpenEvery is how often each helper opens its inbox in the window,
	// as a chat that resumes does: 39 opens in 60 s.
	loadOpenEvery = 20 * time.Second
	// loadBaseline is how long J-MSG-LOAD measures the runtime with one
	// chat, before the helpers connect; the result names it beside the load.
	loadBaseline = 15 * time.Second
)

func init() {
	register(21, "J-MSG-TRIO", runMessagesTrio)
	register(22, "J-MSG-WAKE", runMessagesWake)
	registerTimed(23, "J-MSG-LOAD", func(*options) time.Duration { return 6 * time.Minute }, runMessagesLoad)
}

// openChat connects one stand-in chat of a, binds it as its host does and
// opens its inbox. adapterKey is the Claude Mod's key; "" binds none.
func openChat(ctx context.Context, e *env, r *result, a *agent, title, adapterKey string) (*session, bool) {
	var hostEnv []string
	var codexThread string
	start := ""
	args := map[string]any{"chat_title": title}
	switch a.base {
	case claudeBase:
		hostEnv, start = []string{"CLAUDE_CODE_SESSION_ID=" + newUUID()}, "oa_claude_session_start"
		if adapterKey != "" {
			args["adapter_key"] = adapterKey
		}
	case plugBase:
		start = "oa_chat_start"
	case codexBase:
		// Codex names its thread in each call's metadata; its session-start
		// hook tool takes no arguments.
		start, args = "oa_codex_session_start", map[string]any{}
		if e.installedMessaging != nil {
			home, thread, err := journeyfixture.NewCodexThread(e.work, time.Now())
			if err != nil {
				r.check(a.title+" chat "+title+" connected", false, "prepare the Codex stand-in session: %v", err)
				return nil, false
			}
			hostEnv, codexThread = []string{"CODEX_HOME=" + home}, thread
		} else {
			codexThread = newUUID()
		}
	}
	s, err := e.connect(ctx, a, hostEnv)
	if !r.check(a.title+" chat "+title+" connected", err == nil, "%v", err) {
		return nil, false
	}
	s.name = a.title + " (" + title + ")"
	if codexThread != "" {
		s.meta = mcp.Meta{"threadId": codexThread}
	}
	if a.base == plugBase {
		s.meta = plugChatMeta(title)
	}
	if start != "" {
		bound, text := false, ""
		for i := 0; i < 20 && !bound && ctx.Err() == nil; i++ {
			if i > 0 {
				time.Sleep(500 * time.Millisecond)
			}
			var err error
			var out map[string]any
			_, text, out, err = s.call(ctx, start, args)
			text = firstNonEmpty(text, errString(err))
			bound = err == nil && strings.Contains(text, `"observed"`)
			s.context, _ = out["context"].(string)
		}
		if !r.check(s.name+" bound", bound, "%s", clip(text, 300)) {
			return s, false
		}
	}
	opened, text := false, ""
	for i := 0; i < 10 && !opened && ctx.Err() == nil; i++ {
		if i > 0 {
			time.Sleep(time.Second)
		}
		_, t, out, err := s.call(ctx, "oa_messages_inbox_open", map[string]any{})
		text = firstNonEmpty(t, errString(err))
		opened = err == nil && out["outcome"] == "opened"
	}
	s.calls = 0 // host lifecycle calls are not the agent's
	return s, r.check(s.name+" inbox open", opened, "%s", clip(text, 300))
}

// allowMessages has the person allow from to message the program app once,
// through the access request the result names; true once it is permitted.
func allowMessages(ctx context.Context, e *env, r *result, from *session, app string) bool {
	key := "journey-allow-" + newID()[:8]
	var text string
	for i := 0; i < 4 && ctx.Err() == nil; i++ {
		mark := e.answers.mark()
		_, t, out, err := from.call(ctx, "oa_messages_request_access", map[string]any{"receiver": "app:" + app, "idempotency_key": key})
		text = firstNonEmpty(t, errString(err))
		if err == nil && out["outcome"] == "permitted" {
			from.calls = 0
			return true
		}
		e.answers.waitAnswered(ctx, mark, 60*time.Second)
	}
	return r.check("the person allowed "+from.name+" to message "+app, false, "%s", clip(text, 400))
}

// sendTo is the agent's send to receiver, naming the receiving chat.
// With chat, the chat's context from the agent's own
// conversation, it is one oa_messages_send. Without it, the first send
// answers chat_required with the program's chats, and a second sends with
// the context of the choice titled chooseTitle. It returns the outcome and
// the calls it took.
func sendTo(ctx context.Context, s *session, receiver, chat, chooseTitle, body string) (string, int, string) {
	args := map[string]any{"receiver": receiver, "body": body}
	if chat != "" {
		args["context"] = chat
	}
	calls := 0
	var text string
	for calls < 2 && ctx.Err() == nil {
		calls++
		_, t, out, err := s.call(ctx, "oa_messages_send", args)
		text = firstNonEmpty(t, errString(err))
		outcome, _ := out["outcome"].(string)
		if outcome != "ambiguous_receiver" && outcome != "chat_required" || args["context"] != nil {
			return outcome, calls, text
		}
		choices, _ := out["choices"].([]any)
		for _, c := range choices {
			row, _ := c.(map[string]any)
			if row["ChatTitle"] == chooseTitle {
				args["context"] = row["Context"]
			}
		}
		if args["context"] == nil {
			return outcome, calls, text
		}
	}
	return "", calls, text
}

// receive waits on s's inbox until a message carrying body arrives; it
// returns that message's ID and the last page text.
func receive(ctx context.Context, s *session, body string, limit time.Duration, extra map[string]any) (string, string) {
	deadline := time.Now().Add(limit)
	var seen string
	for time.Now().Before(deadline) && ctx.Err() == nil {
		args := map[string]any{"wait_ms": 5000}
		for k, v := range extra {
			args[k] = v
		}
		_, text, out, err := s.call(ctx, "oa_messages_wait", args)
		if err != nil {
			return "", err.Error()
		}
		seen = text
		if id := messageID(out, body); id != "" {
			return id, text
		}
		// The next read acknowledges this page; without after it replays.
		if after, ok := out["cursor"].(string); ok && after != "" {
			extra = map[string]any{"after": after}
		} else {
			extra = nil
		}
	}
	return "", seen
}

// messageID finds the message whose body is body anywhere in a page.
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
					if id, _ := h["MessageID"].(string); id != "" {
						return id
					}
					if id, _ := h["message_id"].(string); id != "" {
						return id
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

// J-MSG-TRIO: Agent Plug, Claude and Codex pass a message round, each with one
// oa_messages_send naming the receiver and body. A program name alone sends
// nothing, and each send takes two calls: the
// chat_required answer, then the send with the chosen chat's context.
func runMessagesTrio(ctx context.Context, e *env, o *options, r *result) {
	apps := map[string]*agent{}
	for _, a := range []struct{ base, title string }{{plugBase, "Agent Plug"}, {claudeBase, "Claude"}, {codexBase, "Codex"}} {
		got, err := e.enrollAgent(ctx, a.base, a.title)
		if !r.check(a.title+" kept", err == nil, "%v", err) {
			return
		}
		apps[a.base] = got
	}
	var chats []*session
	defer func() {
		for _, s := range chats {
			s.Close()
		}
	}()
	open := func(base, title string) *session {
		s, ok := openChat(ctx, e, r, apps[base], title, "")
		if s != nil {
			chats = append(chats, s)
		}
		if !ok {
			return nil
		}
		return s
	}
	plugChat := open(plugBase, "Journey build")
	claude := open(claudeBase, "Journey review")
	claudeOther := open(claudeBase, "Journey docs")
	codex := open(codexBase, "Journey task")
	if plugChat == nil || claude == nil || claudeOther == nil || codex == nil {
		return
	}
	defer func() { r.Calls = plugChat.calls + claude.calls + codex.calls }()
	if !allowMessages(ctx, e, r, plugChat, claudeBase) || !allowMessages(ctx, e, r, claude, codexBase) || !allowMessages(ctx, e, r, codex, plugBase) {
		return
	}
	round := newID()[:6]
	for _, leg := range []struct {
		from, to          *session
		receiver, chooses string
		calls             int
	}{
		{plugChat, claude, "Claude", "Journey review", 2},
		{claude, codex, "Codex", "Journey task", 2},
		{codex, plugChat, "Agent Plug", "Journey build", 2},
	} {
		body := fmt.Sprintf("round %s: %s to %s", round, leg.from.name, leg.receiver)
		outcome, calls, text := sendTo(ctx, leg.from, leg.receiver, "", leg.chooses, body)
		if !r.check(leg.from.name+" sent to "+leg.receiver+" in "+fmt.Sprint(leg.calls)+" call(s)", outcome == "sent" && calls <= leg.calls, "%d calls: %s", calls, clip(text, 400)) {
			return
		}
		id, seen := receive(ctx, leg.to, body, 45*time.Second, nil)
		if !r.check(leg.to.name+" received it", id != "", "%s", clip(seen, 400)) {
			return
		}
	}
	got, _ := receive(ctx, claudeOther, "round "+round, 2*time.Second, nil)
	r.check("the chat Agent Plug did not choose received nothing", got == "", "%s", got)
}

// J-MSG-WAKE: a note from Agent Plug wakes Claude's chat. The Mod reserves the
// wake; in that reply-only turn Claude reads the note, acknowledges it with
// oa_messages_reply and messages Agent Plug. Agent Plug reads both. S5 lets the
// turn message its own sender in the thread (done/WARM-WAKE-TOOL-SCOPE.md), so
// a refusal fails the journey.
func runMessagesWake(ctx context.Context, e *env, o *options, r *result) {
	plugApp, err := e.enrollAgent(ctx, plugBase, "Agent Plug")
	if !r.check("Agent Plug kept", err == nil, "%v", err) {
		return
	}
	claudeApp, err := e.enrollAgent(ctx, claudeBase, "Claude")
	if !r.check("Claude kept", err == nil, "%v", err) {
		return
	}
	adapterKey := newID() + newID()
	claude, ok := openChat(ctx, e, r, claudeApp, "Journey review", adapterKey)
	if claude != nil {
		defer claude.Close()
	}
	if !ok {
		return
	}
	plugChat, ok := openChat(ctx, e, r, plugApp, "Journey build", "")
	if plugChat != nil {
		defer plugChat.Close()
	}
	if !ok {
		return
	}
	defer func() { r.Calls = plugChat.calls + claude.calls }()
	// Both directions are allowed in turns the person started.
	if !allowMessages(ctx, e, r, plugChat, claudeBase) || !allowMessages(ctx, e, r, claude, plugBase) {
		return
	}
	note := "wake note " + newID()[:6]
	outcome, calls, text := sendTo(ctx, plugChat, "Claude", claude.context, "", note)
	if !r.check("Agent Plug's note sent in one call", outcome == "sent" && calls == 1, "%d calls: %s", calls, clip(text, 400)) {
		return
	}
	// The Mod watches its chat and reserves the wake the note raised.
	var wake, last string
	for deadline := time.Now().Add(30 * time.Second); wake == "" && time.Now().Before(deadline) && ctx.Err() == nil; {
		_, t, out, err := claude.call(ctx, "oa_messages_watch", map[string]any{"wait_ms": 2000, "adapter_key": adapterKey})
		last = firstNonEmpty(t, errString(err))
		wake, _ = out["wake"].(string)
	}
	_, t, reserved, err := claude.call(ctx, "oa_messages_watch", map[string]any{"wait_ms": 0, "adapter_key": adapterKey, "reserve_wake": wake})
	ticket, _ := reserved["wake_ticket"].(string)
	if !r.check("the note wakes Claude's chat and the Mod reserves the wake", wake != "" && ticket != "", "wake %q: %s", wake, clip(firstNonEmpty(t, errString(err), last), 300)) {
		return
	}
	claude.calls = 0 // the Mod's calls are not the turn's
	// The woken turn reads the note with its ticket.
	id, seen := receive(ctx, claude, note, 30*time.Second, map[string]any{"wake_ticket": ticket})
	if !r.check("the woken turn reads the note", id != "", "%s", clip(seen, 400)) {
		return
	}
	ack := "ack " + note
	res, t, out, err := claude.call(ctx, "oa_messages_reply", map[string]any{"message_id": id, "body": ack})
	r.check("the woken turn acknowledges with oa_messages_reply", err == nil && res != nil && !res.IsError && out["outcome"] == "sent", "%s", clip(firstNonEmpty(t, errString(err)), 400))
	follow := "follow-up to " + note
	outcome, _, text = sendTo(ctx, claude, "Agent Plug", plugChat.context, "", follow)
	sent := outcome == "sent"
	r.check("the woken turn messages its sender", sent, "%s", clip(text, 400))
	// The sender reads both.
	got, seen := receive(ctx, plugChat, ack, 30*time.Second, nil)
	r.check("Agent Plug reads the acknowledgement", got != "", "%s", clip(seen, 400))
	if sent {
		got, seen = receive(ctx, plugChat, follow, 30*time.Second, nil)
		r.check("Agent Plug reads the follow-up", got != "", "%s", clip(seen, 400))
	}
	_, t, _, err = claude.call(ctx, "oa_messages_watch", map[string]any{"wait_ms": 0, "adapter_key": adapterKey, "turn": "ended"})
	r.check("the Mod ends the woken turn", err == nil, "%s", clip(firstNonEmpty(t, errString(err)), 200))
}

// J-MSG-LOAD: one Agent Plug process holds 13 helpers, one per session, as on
// the owner's PC. With all of them connected, a send to Claude completes and
// no call answers reply_cancelled. Over 60 s the runtime uses at most
// loadCPUBound of CPU time, and inbox opens answer within inboxOpenBound at
// p95.
func runMessagesLoad(ctx context.Context, e *env, o *options, r *result) {
	plugApp, err := e.enrollAgent(ctx, plugBase, "Agent Plug")
	if !r.check("Agent Plug kept", err == nil, "%v", err) {
		return
	}
	claudeApp, err := e.enrollAgent(ctx, claudeBase, "Claude")
	if !r.check("Claude kept", err == nil, "%v", err) {
		return
	}
	claude, ok := openChat(ctx, e, r, claudeApp, "Journey review", "")
	if claude != nil {
		defer claude.Close()
	}
	if !ok {
		return
	}
	// The baseline: the runtime with one chat for loadBaseline. The person
	// (the answerer polling the Panel) is away while the runtime is measured.
	e.answers.pause()
	baseline, err := cpuOver(e, loadBaseline)
	e.answers.resume()
	if !r.check("runtime CPU time readable", err == nil, "%v", err) {
		return
	}
	helpers := make([]*session, loadHelpers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	sub := &result{}
	for i := range helpers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			local := &result{}
			s, _ := openChat(ctx, e, local, plugApp, fmt.Sprintf("Journey load %d", i+1), "")
			mu.Lock()
			defer mu.Unlock()
			helpers[i] = s
			sub.Checks = append(sub.Checks, local.Checks...)
		}(i)
	}
	wg.Wait()
	if e.installedMessaging != nil {
		slices.SortFunc(sub.Checks, func(a, b check) int { return strings.Compare(a.Name, b.Name) })
		r.Checks = append(r.Checks, sub.Checks...)
	}
	for _, s := range helpers {
		if s != nil {
			defer s.Close()
		}
	}
	var failed []string
	for _, c := range sub.Checks {
		if !c.Pass {
			failed = append(failed, c.Name+": "+clip(c.Detail, 160))
		}
	}
	if !r.check(fmt.Sprintf("%d Agent Plug helpers connected at once, each with its chat inbox open", loadHelpers), len(failed) == 0, "%s", strings.Join(failed, "; ")) {
		return
	}
	sender := helpers[loadHelpers/2]
	if !allowMessages(ctx, e, r, sender, claudeBase) {
		return
	}

	e.answers.pause()
	defer e.answers.resume()
	before, err := processCPU(e.runtimeCmd.Process.Pid)
	if !r.check("runtime CPU time readable with the helpers connected", err == nil, "%v", err) {
		return
	}
	started := time.Now()
	type sample struct {
		took time.Duration
		text string
		ok   bool
	}
	var samples []sample
	var sendOutcome, sendText string
	var sendCalls int
	body := "under load " + newID()[:6]
	for i, s := range helpers {
		wg.Add(1)
		go func(i int, s *session) {
			defer wg.Done()
			// Each helper opens its inbox every loadOpenEvery, staggered
			// across the helpers.
			next := started.Add(time.Duration(i) * loadOpenEvery / loadHelpers)
			for ctx.Err() == nil && next.Sub(started) < loadWindow {
				if wait := time.Until(next); wait > 0 {
					time.Sleep(wait)
				}
				if s == sender && sendCalls == 0 && time.Since(started) >= loadWindow/2 {
					outcome, calls, text := sendTo(ctx, s, "Claude", claude.context, "", body)
					mu.Lock()
					sendOutcome, sendCalls, sendText = outcome, calls, text
					mu.Unlock()
				}
				t0 := time.Now()
				_, text, out, err := s.call(ctx, "oa_messages_inbox_open", map[string]any{})
				took := time.Since(t0)
				mu.Lock()
				samples = append(samples, sample{took, firstNonEmpty(text, errString(err)), err == nil && out["outcome"] == "opened"})
				mu.Unlock()
				next = next.Add(loadOpenEvery)
			}
		}(i, s)
	}
	wg.Wait()
	if wait := time.Until(started.Add(loadWindow)); wait > 0 {
		time.Sleep(wait)
	}
	after, err := processCPU(e.runtimeCmd.Process.Pid)
	elapsed := time.Since(started)
	used := after - before
	// A window a slow call stretched is held to the same share of one core.
	r.check(fmt.Sprintf("runtime CPU over %s with %d helpers at most %s", loadWindow, loadHelpers, loadCPUBound),
		err == nil && used.Seconds()/elapsed.Seconds() <= loadCPUBound.Seconds()/loadWindow.Seconds(),
		"%s CPU in %s (%.1f%% of one core; %s with one chat over %s before the helpers) %s", used.Round(10*time.Millisecond), elapsed.Round(time.Second),
		100*used.Seconds()/elapsed.Seconds(), baseline.Round(10*time.Millisecond), loadBaseline, errString(err))

	var took []time.Duration
	var cancelled, notOpened []string
	for _, s := range samples {
		took = append(took, s.took)
		if strings.Contains(s.text, "reply_cancelled") {
			cancelled = append(cancelled, clip(s.text, 160))
		} else if !s.ok {
			notOpened = append(notOpened, clip(s.text, 160))
		}
	}
	slices.Sort(took)
	p95 := time.Duration(0)
	if len(took) > 0 {
		p95 = took[(len(took)*95+99)/100-1]
	}
	r.check(fmt.Sprintf("inbox open p95 under %s", inboxOpenBound), len(took) >= loadHelpers && p95 < inboxOpenBound,
		"p95 %s over %d opens (max %s)", p95.Round(time.Millisecond), len(took), func() time.Duration {
			if len(took) == 0 {
				return 0
			}
			return took[len(took)-1]
		}().Round(time.Millisecond))
	r.check("every inbox open under load answers opened", len(notOpened) == 0, "%d not opened: %s", len(notOpened), strings.Join(first(notOpened, 3), " | "))
	r.check("the send under load completes in one call", sendOutcome == "sent" && sendCalls == 1, "%d calls: %s", sendCalls, clip(sendText, 400))
	if strings.Contains(sendText, "reply_cancelled") {
		cancelled = append(cancelled, "send: "+clip(sendText, 160))
	}
	// A cancelled reply the helpers logged but no result showed counts too.
	for _, log := range agentLogs(e, plugBase) {
		raw, err := os.ReadFile(log)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "reply_cancelled") {
				cancelled = append(cancelled, "helper log: "+clip(strings.TrimSpace(line), 160))
			}
		}
	}
	r.check("no call answers reply_cancelled", len(cancelled) == 0, "%d: %s", len(cancelled), strings.Join(first(cancelled, 3), " | "))
	if sendOutcome == "sent" {
		id, seen := receive(ctx, claude, body, 45*time.Second, nil)
		r.check("Claude receives the message sent under load", id != "", "%s", clip(seen, 400))
	}
	r.Calls = claude.calls
	for _, s := range helpers {
		r.Calls += s.calls
	}
	raw, _ := json.Marshal(map[string]any{"cpu_ms": used.Milliseconds(), "window_ms": elapsed.Milliseconds(), "opens": len(took), "p95_ms": p95.Milliseconds(),
		"baseline_cpu_ms": baseline.Milliseconds(), "baseline_window_ms": loadBaseline.Milliseconds()})
	r.Note = string(raw)
}

func first(items []string, n int) []string {
	if len(items) > n {
		return items[:n]
	}
	return items
}

// cpuOver is the runtime's CPU time over d.
func cpuOver(e *env, d time.Duration) (time.Duration, error) {
	before, err := processCPU(e.runtimeCmd.Process.Pid)
	if err != nil {
		return 0, err
	}
	time.Sleep(d)
	after, err := processCPU(e.runtimeCmd.Process.Pid)
	return after - before, err
}

// processCPU is a process's kernel and user CPU time so far.
func processCPU(pid int) (time.Duration, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	ticks := func(f windows.Filetime) time.Duration {
		return time.Duration(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) * 100
	}
	return ticks(kernel) + ticks(user), nil
}
