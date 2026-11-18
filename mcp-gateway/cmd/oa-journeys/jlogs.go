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
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// J-LOGS (experience-matrix "Ask Agent Plug about a system error" and scene 5
// "Tell me why this request failed", E6/E7; backlog/A-F19.md): a registered
// app and the driver write unrelated records. A kept agent follows records
// about its own refused inference request under its existing permission.
// This read adds no prompt or permission. Another app's records stay outside
// the kept agent's request reader.
func init() {
	if raw := os.Getenv(logFixtureEnv); raw != "" {
		os.Exit(writeLogFixture(raw))
	}
	register(70, "J-LOGS", runLogs)
}

const (
	logFixtureEnv = "OA_JOURNEY_LOG_FIXTURE"
	logFixtureApp = "journey-render"
	levelError    = 8
)

type logFixture struct {
	Endpoint       string `json:"endpoint"`
	RuntimeProgram string `json:"runtime_program"`
	Label          string `json:"label"`
}

// writeLogFixture runs in the fixture app's process: one error record through
// the isolated runtime's logging service, nothing else.
func writeLogFixture(raw string) int {
	var f logFixture
	if err := json.Unmarshal([]byte(raw), &f); err != nil || f.Endpoint == "" || !filepath.IsAbs(f.RuntimeProgram) {
		fmt.Fprintln(os.Stderr, "log fixture: endpoint and absolute runtime_program required")
		return 2
	}
	machine, err := isolatedMachine(f.Endpoint, f.RuntimeProgram)
	if err != nil {
		fmt.Fprintln(os.Stderr, "log fixture:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	log, err := machine.ResolveLoggingSink(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		fmt.Fprintln(os.Stderr, "log fixture:", err)
		return 1
	}
	if err := log.WithContext(ctx).Write(logRecord(levelError, "render failed: "+f.Label+" could not open its output folder", map[string]string{"fixture": f.Label, "step": "save"})); err != nil {
		fmt.Fprintln(os.Stderr, "log fixture:", err)
		return 1
	}
	return 0
}

func isolatedMachine(endpoint, runtime string) (*facade.Machine, error) {
	who, err := identity.Self()
	if err != nil {
		return nil, err
	}
	return facade.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(runtime))}), nil
}

func runLogs(ctx context.Context, e *env, o *options, r *result) {
	label := "journey-fixture-" + newID()[:8]
	noise := "journey-noise-" + newID()[:8]
	program, err := registerLogFixtureApp(ctx, e)
	if !r.check("fixture app registered", err == nil, "%v", err) {
		return
	}
	// A record from another source: the driver itself.
	if lg, lerr := e.machine.ResolveLoggingSink(ctx, facade.Requirements{Scope: facade.ScopeLocal}); lerr == nil {
		lerr = lg.WithContext(ctx).Write(logRecord(levelError, "unrelated failure "+noise, map[string]string{"fixture": noise}))
		r.check("unrelated record written by another source", lerr == nil, "%v", lerr)
	} else {
		r.check("unrelated record written by another source", false, "%v", lerr)
	}
	cfg, _ := json.Marshal(logFixture{Endpoint: e.endpoint, RuntimeProgram: e.runtime, Label: label})
	cmd := childproc.Hidden(exec.CommandContext(ctx, program))
	cmd.Env = append(os.Environ(), logFixtureEnv+"="+string(cfg))
	out, err := cmd.CombinedOutput()
	if !r.check("fixture error written through OA logging", err == nil, "%v %s", err, strings.TrimSpace(string(out))) {
		return
	}

	a, err := e.enrollAgent(ctx, plugBase, "Agent Plug")
	if !r.check("agent app kept", err == nil, "%v", err) {
		return
	}
	s, err := e.connectChat(ctx, a)
	if !r.check("agent connected", err == nil, "%v", err) {
		return
	}
	defer s.Close()
	defer func() { r.Calls = s.calls }()

	if !r.check("a log-reading tool is listed (A-F19: the agent reads its own failed request)", s.tools["oa_logs_follow"] != nil, "tools: %s", toolNames(s.tools)) {
		return
	}
	// Start with an exact cursor from the same caller-log reader. A follow
	// with no cursor starts at the end and would miss the failure.
	ownMark := e.answers.mark()
	ownSince := logwire.FormatTimestamp(time.Now().UTC())
	res, text, body, err := s.call(ctx, "oa_api_read", map[string]any{
		"contract": "abstraction.logging/reader@2", "method": "ReadAboutCaller",
		"arguments": map[string]any{"since": ownSince, "cursor": "end", "max_records": 64, "max_bytes": 65536},
	})
	baseline, _ := body["value"].(map[string]any)
	cursor, _ := baseline["next"].(string)
	permitted := baseline["outcome"] == "page" && cursor != ""
	refused := baseline["outcome"] == "not_permitted" && len(logRecords(baseline)) == 0
	permissionReported := res != nil && (permitted && !res.IsError || refused && res.IsError)
	if !r.check("the native caller reader reports its existing permission", err == nil && permissionReported, "%s", clip(firstNonEmpty(text, errString(err)), 300)) {
		return
	}

	const missing = "journey-missing-model"
	started := time.Now().UTC()
	_, ftext, fout, ferr := s.call(ctx, "oa_inference_complete", map[string]any{"model": missing, "prompt": "hello", "hosting": "local", "max_output": 16})
	r.check("the agent's own request failed", ferr == nil && fout["outcome"] == "no_host", "%s", clip(firstNonEmpty(ftext, errString(ferr)), 300))
	args := map[string]any{"about": "my_requests", "since": ownSince}
	if permitted {
		args["cursor"] = cursor
	}
	res, text, body, err = s.call(ctx, "oa_logs_follow", args)
	if permitted {
		records := logRecords(body)
		matched, foreign := false, false
		for _, rec := range records {
			msg, _ := firstOf(rec, "msg", "Msg").(string)
			when, _ := firstOf(rec, "time", "Time").(string)
			at, timeErr := time.Parse(time.RFC3339Nano, when)
			attrs, _ := firstOf(rec, "attrs", "Attrs").(map[string]any)
			matched = matched || strings.HasPrefix(msg, "abstraction.inference/chat@") && attrs["model"] == missing && attrs["outcome"] == "no_host" && timeErr == nil && !at.Before(started) && !at.After(time.Now())
			foreign = foreign || strings.Contains(msg, label) || strings.Contains(msg, noise)
		}
		r.check("the failed caller request's source and time were read without foreign records", err == nil && body["outcome"] == "page" && matched && !foreign,
			"%d records; %s", len(records), clip(firstNonEmpty(text, errString(err)), 300))
	} else {
		wording := sentence(res, text, body)
		r.check("caller logs preserve the native refusal without records", err == nil && body["outcome"] == "not_permitted" && len(logRecords(body)) == 0 && wording != "",
			"%s", clip(firstNonEmpty(text, errString(err)), 300))
	}
	read, share := logQuestions(e.answers.since(ownMark))
	r.check("caller-bound inspection opened no new log consent", read == "" && share == "", "read question %q, share question %q", read, share)

	// The kept helper's caller reader cannot switch to another application.
	res, text, body, err = s.call(ctx, "oa_logs_follow", map[string]any{"app": logFixtureApp})
	wording := sentence(res, text, body)
	r.check("the agent cannot use its request reader for another app's records", err == nil && body["outcome"] == "not_permitted" && len(logRecords(body)) == 0 && wording != "",
		"%s", clip(firstNonEmpty(text, errString(err)), 300))
	r.deferred("another app's logs read with separate read and share questions (E7)", "0.9.0", false, wording, "%s", clip(text, 300))
}

// logQuestions names the read and share questions the person saw.
func logQuestions(seen []asked) (read, share string) {
	for _, q := range seen {
		t := strings.ToLower(q.Text)
		switch {
		case strings.Contains(t, "share logs") || strings.Contains(t, "share the logs") || strings.Contains(t, "log-source"):
			share = q.Text + " -> " + q.Answer
		case strings.Contains(t, "read logs") || strings.Contains(t, "read the logs") || strings.Contains(t, "history.read") || strings.Contains(t, "records about its own requests"):
			read = q.Text + " -> " + q.Answer
		}
	}
	return read, share
}

// registerLogFixtureApp places a copy of this driver as the fixture app and
// registers it under its name.
func registerLogFixtureApp(ctx context.Context, e *env) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(e.work, "apps", logFixtureApp)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	program := filepath.Join(dir, logFixtureApp+".exe")
	if _, err := os.Stat(program); err != nil {
		if err := copyFile(self, program); err != nil {
			return "", err
		}
	}
	directory, err := e.machine.ResolveApplicationsV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return "", fmt.Errorf("resolve applications: %w", err)
	}
	register := func() (fwire.ApplicationChange, error) {
		return directory.WithContext(ctx).Register(fwire.ApplicationDescriptor{Name: logFixtureApp, Program: identity.CanonicalProgramPath(program), Title: "Journey Render"})
	}
	// A new app's name waits for the person's connect answer; the answerer
	// gives it and the app registers again, as a real app does.
	mark := e.answers.mark()
	change, err := register()
	for tries := 0; err == nil && change.Outcome == fwire.ApplicationOutcomeForbidden && change.Reason == "name_pending" && tries < 4; tries++ {
		e.answers.waitAnswered(ctx, mark, 60*time.Second)
		mark = e.answers.mark()
		change, err = register()
	}
	if err != nil {
		return "", err
	}
	if change.Outcome != fwire.ApplicationOutcomeApplied {
		return "", fmt.Errorf("register %s: %s %s", logFixtureApp, change.Outcome, change.Reason)
	}
	return identity.CanonicalProgramPath(program), nil
}

// logRecords finds the log records in a tool result.
func logRecords(st map[string]any) []map[string]any {
	var out []map[string]any
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if _, ok := firstOf(t, "msg", "Msg").(string); ok {
				out = append(out, t)
				return
			}
			for _, c := range t {
				walk(c)
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(st)
	return out
}

// logRecord is one record as a writer sends it to sink@1, with the writer's
// unverified self claim.
func logRecord(level int64, msg string, attrs map[string]string) logwire.Record {
	return logwire.Record{Schema: 1, Time: logwire.FormatTimestamp(time.Now()), Level: level, Msg: msg, Attrs: attrs,
		Identity: []logwire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}}}
}
