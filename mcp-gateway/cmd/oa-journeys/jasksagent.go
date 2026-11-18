//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
)

// J-ASKS-AGENT checks the existing Asks service's refusal of the
// journey-started Claude connector. Picture and rights-playground questions
// still reach the person, and App A can read its dummy secret after approval.
func init() {
	registerTimed(81, asksAgentJourney, func(*options) time.Duration { return 6 * time.Minute }, runAsksAgent)
}

const (
	asksAgentJourney         = "J-ASKS-AGENT"
	playgroundIsolatedPrefix = "rights-playground-"
	// playgroundProgram is examples/rights-playground, built by journeys.py.
	playgroundProgram = "rights-playground.exe"
)

func runAsksAgent(ctx context.Context, e *env, _ *options, r *result) {
	if _, err := os.Stat(filepath.Join(e.bin, playgroundProgram)); err != nil {
		r.check("the rights playground is built", false, "%v", err)
		return
	}
	if !ensureJourneyImageProvider(ctx, e, r) {
		return
	}
	if err := writePicturePolicy(ctx, e, testImageModel); !r.check("picture policy written", err == nil, "%v", err) {
		return
	}
	claude, err := e.enrollAgent(ctx, "oa-claude-integration", "Claude")
	if !r.check("Claude's connection kept", err == nil, "%v", err) {
		return
	}
	ca, err := e.connect(ctx, claude, []string{"CLAUDE_CODE_SESSION_ID=" + newUUID()})
	if !r.check("Claude connected", err == nil, "%v", err) {
		return
	}
	defer ca.Close()
	adapterKey := newID() + newID()
	_, text, _, err := ca.call(ctx, "oa_claude_session_start", map[string]any{"chat_title": "Journey answers", "adapter_key": adapterKey})
	r.check("Claude's chat bound with the Mod's key", err == nil && strings.Contains(text, `"observed"`), "%s", clip(firstNonEmpty(text, errString(err)), 300))
	opened := false
	for i := 0; i < 5 && !opened; i++ {
		if i > 0 {
			time.Sleep(time.Second)
		}
		_, text, _, err = ca.call(ctx, "oa_messages_inbox_open", map[string]any{})
		opened = err == nil && strings.Contains(text, `"opened"`)
	}
	if !r.check("Claude's inbox open", opened, "%s", clip(firstNonEmpty(text, errString(err)), 300)) {
		return
	}
	codex, err := e.enrollAgent(ctx, askerBase, "Codex")
	if !r.check("Codex's connection kept", err == nil, "%v", err) {
		return
	}
	cx, err := e.connect(ctx, codex, nil)
	if !r.check("journey Codex connector connected", err == nil, "%v", err) {
		return
	}
	defer cx.Close()
	defer func() { r.Calls = ca.calls + cx.calls }()
	checkPersonPictureQuestion(ctx, e, r, ca, cx, codex.program)
	runPlaygroundAsks(ctx, e, r, ca)
}

// runPlaygroundAsks runs examples/rights-playground's App A and the command
// line's rights change against this runtime, with ca as the Claude connector.
func runPlaygroundAsks(ctx context.Context, e *env, r *result, ca *session) {
	appA, appB := filepath.Join(e.work, "Playground A.exe"), filepath.Join(e.work, "Playground B.exe")
	for _, to := range []string{appA, appB} {
		if err := copyFile(filepath.Join(e.bin, playgroundProgram), to); !r.check("playground app placed: "+filepath.Base(to), err == nil, "%v", err) {
			return
		}
	}
	ready := filepath.Join(e.work, "source-ready.json")
	source := childproc.Hidden(exec.Command(appA, "source", "--ready-file", ready))
	source.Stdout, source.Stderr = mustLog(e.work, "playground-source.log"), mustLog(e.work, "playground-source.err.log")
	if err := source.Start(); !r.check("dummy receiver started", err == nil, "%v", err) {
		return
	}
	e.procs = append(e.procs, source)
	own(source.Process.Pid)
	var origin struct {
		Origin string `json:"origin"`
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if raw, err := os.ReadFile(ready); err == nil && json.Unmarshal(raw, &origin) == nil && origin.Origin != "" {
			break
		}
	}
	if !r.check("dummy receiver ready", origin.Origin != "", "no ready file") {
		return
	}
	connection := filepath.Join(e.work, "connection.json")
	record, _ := json.Marshal(map[string]any{"version": 1, "isolated": e.isolated, "endpoint": e.endpoint, "runtime_program": e.runtime,
		"state_dir": e.state, "app_a": appA, "app_b": appB, "origin": origin.Origin})
	if err := os.WriteFile(connection, record, 0o600); !r.check("playground connection written", err == nil, "%v", err) {
		return
	}
	run := func(exe string, args ...string) (string, error) {
		cmd := childproc.Hidden(exec.CommandContext(ctx, exe, append(args, "--connection", connection)...))
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}

	// Design A: the command line's rights grant waits for the person's
	// popup; the agent is not offered it and its answer is refused.
	e.answers.pause()
	setupDone := make(chan string, 1)
	go func() {
		out, err := run(appA, "setup")
		setupDone <- fmt.Sprintf("%s %v", out, errString(err))
	}()
	change := waitPanelQuestion(ctx, e, func(q askedRow) bool { return q.Key == "rights.change" }, 45*time.Second)
	if r.check("the command line's rights grant asks the person (design A)", change.ID != "", "no rights.change question within 45 s") {
		agentRefused(ctx, r, ca, change, "the command line's rights change")
	}
	e.answers.resume()
	setup := <-setupDone
	r.check("playground setup completes after the person allows", strings.Contains(setup, "setup complete"), "%s", clip(setup, 400))

	// App A reads the dummy secret: a typed permission request (credentials
	// CRED-S2), on the person's Permissions list.
	e.answers.pause()
	first, ferr := run(appA, "read", "alpha")
	e.logf("App A first read: %s %v", first, ferr)
	read := waitPermissionRequest(ctx, e, "Playground A", 20*time.Second)
	if r.check("App A's read asks the person", read.ID != "", "first read: %s %v", clip(first, 200), ferr) {
		agentRefused(ctx, r, ca, read, "App A's read of the dummy secret")
	}
	e.answers.resume()
	if read.ID != "" {
		e.answers.waitIDs(ctx, []string{read.ID}, 30*time.Second)
	}
	again, aerr := run(appA, "read", "alpha")
	r.check("App A's read proceeds after the person allows", aerr == nil && strings.Contains(again, "Read alpha succeeded"), "%s %v", clip(again, 300), aerr)
	_, _ = run(appA, "reset-secrets")
}

// agentRefused verifies that the connector cannot read or answer the
// person-only occurrence that the Panel already showed.
func agentRefused(ctx context.Context, r *result, ca *session, q askedRow, what string) {
	res, text, out, err := ca.call(ctx, "oa_asks_list_answerable", map[string]any{"limit": 32})
	records, _ := out["records"].([]any)
	r.check("Claude cannot list "+what, err == nil && res != nil && !res.IsError && out["outcome"] == "forbidden" && len(records) == 0,
		"%s", clip(firstNonEmpty(text, errString(err)), 300))
	if !r.check("Claude's answer tool is unlisted", ca.tools["oa_asks_answer"] == nil, "tools: %s", toolNames(ca.tools)) {
		return
	}
	checkConnectorAnswerRefusal(ctx, ca, r, "oa_asks_answer", map[string]any{"id": q.ID, "option": "allow"}, "Claude's answer to "+what+" is refused")
}

// waitPermissionRequest waits for a typed permission request on the Panel's
// Permissions list whose instruction names about.
func waitPermissionRequest(ctx context.Context, e *env, about string, limit time.Duration) askedRow {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(250 * time.Millisecond) {
		var page struct {
			Requests []struct {
				ID          string `json:"id"`
				Instruction string `json:"instruction"`
			} `json:"requests"`
		}
		if _, err := e.panel(ctx, "GET", "/rights/requests", nil, &page); err != nil {
			continue
		}
		for _, q := range page.Requests {
			if strings.Contains(q.Instruction, about) {
				e.logf("permission request for the person: %s %q", q.ID, q.Instruction)
				return askedRow{ID: q.ID, Text: q.Instruction}
			}
		}
	}
	return askedRow{}
}

// waitPanelQuestion waits for an unanswered question on the Panel's
// Questions page that match accepts.
func waitPanelQuestion(ctx context.Context, e *env, match func(askedRow) bool, limit time.Duration) askedRow {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(250 * time.Millisecond) {
		var page struct{ Records []askedRow }
		if _, err := e.panel(ctx, "GET", "/questions", nil, &page); err != nil {
			continue
		}
		for _, q := range page.Records {
			if q.Option == "" && match(q) {
				e.logf("question for the person: %s %s %q", q.Key, q.About, clip(q.Text, 200))
				return q
			}
		}
	}
	return askedRow{}
}
