//go:build windows

package examplewalk

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// walk is one isolated runtime with the notes example registered and running.
type walk struct {
	t        *testing.T
	dir      string
	runtime  string
	gateway  string
	notes    string
	endpoint string
	machine  *facade.Machine
	person   *person
}

func checkout(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no source path")
	}
	// A build with -trimpath records a module path here; go test runs in the
	// package folder, which then stands in for it.
	here := filepath.Dir(file)
	if !filepath.IsAbs(here) {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		here = wd
	}
	return filepath.Dir(filepath.Dir(here))
}

func build(t *testing.T, module, out string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "-C", module, "build", "-buildvcs=false", "-o", out, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", module, err, output)
	}
}

// newWalk builds the runtime, the gateway and the notes example with
// manifest as its embedded application manifest, starts the runtime, and
// plays the person, who allows every question.
func newWalk(t *testing.T, manifest []byte) *walk {
	t.Helper()
	library := os.Getenv("OA_APPMODEL_TEST_LIBRARY")
	if library == "" {
		t.Skip("OA_APPMODEL_TEST_LIBRARY names no built abstraction_facade_appmodel.dll")
	}
	root := checkout(t)
	w := &walk{t: t, dir: t.TempDir()}
	w.runtime = filepath.Join(w.dir, "openabstractions.exe")
	w.gateway = filepath.Join(w.dir, "openabstractions-mcp.exe")
	appDir := filepath.Join(w.dir, "notes")
	if err := os.Mkdir(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.notes = filepath.Join(appDir, "notes-app.exe")
	build(t, filepath.Join(root, "serve"), w.runtime)
	build(t, filepath.Join(root, "mcp-gateway"), w.gateway)
	build(t, filepath.Join(root, "examples", "notes-app"), w.notes)
	if err := plugtest.StampNamedResources(w.notes, map[string][]byte{plugtest.ApplicationManifestResource: manifest}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(library)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, filepath.Base(library)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd, endpoint, err := plugtest.StartRuntime(t.Context(), plugtest.RuntimeStart{
		Program: w.runtime, Isolated: fmt.Sprintf("notes-walk-%d", rand.Uint64N(1e10)), StateDir: filepath.Join(w.dir, "state"),
		Operator: self, Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("start runtime: %v\n%s", err, stderr.String())
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	w.endpoint = endpoint
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	w.machine = facade.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(w.runtime))})
	w.person = watchQuestions(t, w.machine)
	return w
}

func (w *walk) env() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "ABSTRACTION_RUNTIME_ENDPOINT=") {
			out = append(out, kv)
		}
	}
	return append(out, "ABSTRACTION_RUNTIME_ENDPOINT="+w.endpoint)
}

// register runs notes-app as a developer does: the first run asks the
// person, and the run after the answer registers it.
func (w *walk) register() {
	w.t.Helper()
	for range 2 {
		answered := w.person.count()
		cmd := exec.CommandContext(w.t.Context(), w.notes)
		cmd.Env = w.env()
		out, err := cmd.CombinedOutput()
		if err != nil {
			w.t.Fatalf("notes-app: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "registered: notes-app") {
			return
		}
		w.person.waitBeyond(w.t, answered)
	}
	w.t.Fatal("notes-app did not register after the person allowed it")
}

// start asks the runtime to start the registered notes-app, as the Panel's
// operator does.
func (w *walk) start() {
	w.t.Helper()
	binding, err := w.machine.ResolveService(w.t.Context(), "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		w.t.Fatal(err)
	}
	result, err := applications.NewApplicationsClient(binding.Transport().WithContext(w.t.Context())).Activate(fmt.Sprintf("walk-%d", rand.Uint64()), applications.ActivateRequest{Application: "notes-app"})
	if err != nil || result.Instance == "" {
		w.t.Fatalf("start notes-app: %+v %v", result, err)
	}
}

// person answers every question with Allow through the answer path the
// question window uses, and records each question's permission.
type person struct {
	mu      sync.Mutex
	changed *sync.Cond
	asked   []string
}

func (p *person) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

func (p *person) waitBeyond(t *testing.T, n int) {
	t.Helper()
	done := context.AfterFunc(t.Context(), func() {
		p.mu.Lock()
		p.changed.Broadcast()
		p.mu.Unlock()
	})
	defer done()
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.asked) <= n && t.Context().Err() == nil {
		p.changed.Wait()
	}
}

func (p *person) about(action string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, a := range p.asked {
		if strings.HasPrefix(a, action+" ") {
			n++
		}
	}
	return n
}

func watchQuestions(t *testing.T, machine *facade.Machine) *person {
	p := &person{}
	p.changed = sync.NewCond(&p.mu)
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() { stop(); wg.Wait() })
	wg.Go(func() {
		op, err := machine.ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			t.Errorf("questions: %v", err)
			return
		}
		caller, err := machine.ObserveCaller(ctx)
		if err != nil {
			t.Errorf("questions: %v", err)
			return
		}
		rules, err := machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			t.Errorf("questions: %v", err)
			return
		}
		answered := map[string]bool{}
		cursor := ""
		for ctx.Err() == nil {
			wait := int64(30000)
			if deadline, ok := t.Deadline(); ok {
				wait = max(0, min(wait, time.Until(deadline).Milliseconds()))
			}
			page, err := op.ObserveContext(ctx, cursor, wait)
			if err != nil {
				return
			}
			cursor = page.Next
			for _, change := range page.Changes {
				id := string(change.ID)
				if change.State != asksapi.OccurrenceStatePending || answered[id] || change.Kind != asksapi.OccurrenceKindQuestion {
					continue
				}
				answered[id] = true
				about := id
				if asker, err := op.ReadQuestionAskerContext(ctx, id); err == nil {
					if perm := asker.Details.Permission; perm != nil && len(perm.Targets) > 0 {
						about = perm.Targets[0].Action + " " + perm.Targets[0].Resource
					} else if rec := asker.Details.Question.Question.Record; rec != nil {
						about = rec.Key + " " + rec.Asker
					}
				}
				if _, err := grants.AnswerQuestion(ctx, op, rules, caller.Account, id, "allow"); err != nil {
					t.Errorf("answer %s: %v", about, err)
				}
				t.Logf("person allowed: %s", about)
				p.mu.Lock()
				p.asked = append(p.asked, about)
				p.changed.Broadcast()
				p.mu.Unlock()
			}
		}
	})
	return p
}

// client is a plain MCP client: newline-delimited JSON-RPC over the
// gateway's standard input and output.
type client struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	id  int
}

func (w *walk) mcp() *client {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), w.gateway)
	cmd.Env = w.env()
	in, err := cmd.StdinPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
		if w.t.Failed() {
			w.t.Logf("gateway stderr:\n%s", stderr.String())
		}
	})
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 64<<10), 8<<20)
	c := &client{t: w.t, in: in, out: scan}
	c.request("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "plain-client", "version": "1"}})
	c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return c
}

func (c *client) send(v any) {
	c.t.Helper()
	line, err := json.Marshal(v)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.in.Write(append(line, '\n')); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) request(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	for c.out.Scan() {
		var reply map[string]any
		if json.Unmarshal(c.out.Bytes(), &reply) != nil {
			continue
		}
		if id, ok := reply["id"].(float64); ok && int(id) == c.id {
			if e, ok := reply["error"]; ok {
				c.t.Fatalf("%s: %v", method, e)
			}
			result, _ := reply["result"].(map[string]any)
			return result
		}
	}
	c.t.Fatalf("%s: the gateway closed its output: %v", method, c.out.Err())
	return nil
}

// tool calls one tool and returns its result as JSON: the structured
// content, else the first text content.
func (c *client) tool(name string, arguments map[string]any) (any, bool) {
	c.t.Helper()
	result := c.request("tools/call", map[string]any{"name": name, "arguments": arguments})
	isError, _ := result["isError"].(bool)
	if s, ok := result["structuredContent"]; ok && s != nil {
		return s, isError
	}
	if content, ok := result["content"].([]any); ok && len(content) > 0 {
		if first, ok := content[0].(map[string]any); ok {
			var v any
			if text, _ := first["text"].(string); json.Unmarshal([]byte(text), &v) == nil {
				return v, isError
			}
			return first["text"], isError
		}
	}
	return result, isError
}

// find returns the first string value of key anywhere in v.
func find(v any, key string) string {
	switch x := v.(type) {
	case map[string]any:
		if s, ok := x[key].(string); ok && s != "" {
			return s
		}
		for _, value := range x {
			if s := find(value, key); s != "" {
				return s
			}
		}
	case []any:
		for _, value := range x {
			if s := find(value, key); s != "" {
				return s
			}
		}
	}
	return ""
}

func text(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func readManifest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(checkout(t), "examples", "notes-app", "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestNotesExampleWalk: a developer builds and registers the notes example,
// and a plain MCP client reads it, adds a note after the person's answer,
// is refused with a stale revision, and deletes twice, each delete asked.
func TestNotesExampleWalk(t *testing.T) {
	w := newWalk(t, readManifest(t))
	w.register()
	w.start()
	c := w.mcp()

	tools := text(c.request("tools/list", map[string]any{}))
	for _, name := range []string{"oa_applications_list", "oa_applications_describe", "oa_applications_commands_list", "oa_applications_command_call"} {
		if !strings.Contains(tools, `"`+name+`"`) {
			t.Fatalf("tools/list lacks %s: %s", name, tools)
		}
	}
	if listed, _ := c.tool("oa_applications_list", map[string]any{}); !strings.Contains(text(listed), "notes-app") {
		t.Fatalf("oa_applications_list does not list notes-app: %s", text(listed))
	}
	described, isError := c.tool("oa_applications_describe", map[string]any{"application": "notes-app"})
	instance := find(described, "instance")
	if isError || instance == "" {
		t.Fatalf("describe: %s", text(described))
	}
	commands, _ := c.tool("oa_applications_commands_list", map[string]any{"application": "notes-app", "instance": instance})
	for _, name := range []string{"note.read", "note.add", "note.delete"} {
		if !strings.Contains(text(commands), name) {
			t.Fatalf("commands lack %s: %s", name, text(commands))
		}
	}
	call := func(tool string, arguments map[string]any, extra map[string]any) (any, bool) {
		t.Helper()
		request := map[string]any{"application": "notes-app", "instance": instance, "tool": tool, "arguments": arguments}
		for k, v := range extra {
			request[k] = v
		}
		return c.tool("oa_applications_command_call", request)
	}
	read, isError := call("note.read", map[string]any{"id": "1"}, nil)
	if isError || !strings.Contains(text(read), "Welcome to notes-app.") {
		t.Fatalf("note.read: %s", text(read))
	}
	// The revision the agent read the notes at.
	snapshot, _ := c.tool("oa_applications_describe", map[string]any{"application": "notes-app"})
	contextName, revision := find(snapshot, "context"), find(snapshot, "revision")
	if contextName == "" || revision == "" {
		t.Fatalf("describe names no context and revision: %s", text(snapshot))
	}
	added, isError := call("note.add", map[string]any{"text": "Buy milk"}, map[string]any{"context": contextName, "expected_revision": revision})
	if isError || find(added, "outcome") != "applied" {
		t.Fatalf("note.add: %s", text(added))
	}
	if w.person.about("abstraction.facade/command.edit") == 0 {
		t.Fatal("the edit was applied without a question to the person")
	}
	stale, isError := call("note.add", map[string]any{"text": "Old view"}, map[string]any{"context": contextName, "expected_revision": revision})
	if outcome := find(stale, "outcome"); !isError || outcome == "applied" {
		t.Fatalf("a call with the revision before the edit was applied: %s", text(stale))
	}
	for _, id := range []string{"1", find(added, "id")} {
		deleted, isError := call("note.delete", map[string]any{"id": id}, map[string]any{"context": contextName, "idempotency_key": "delete-" + id})
		if isError || find(deleted, "outcome") != "applied" {
			t.Fatalf("note.delete %s: %s", id, text(deleted))
		}
	}
	if n := w.person.about("abstraction.facade/command.destroy"); n != 2 {
		t.Fatalf("two deletes asked the person %d times", n)
	}
}

// TestNotesExampleWithoutDeclarationListsNoCommand: the same program with a
// manifest that declares no command lists none, and a call is refused.
func TestNotesExampleWithoutDeclarationListsNoCommand(t *testing.T) {
	var manifest map[string]any
	if err := json.Unmarshal(readManifest(t), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["offers"] = map[string]any{"version": "appmodel@1", "commands": []any{}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	w := newWalk(t, raw)
	w.register()
	w.start()
	c := w.mcp()
	described, _ := c.tool("oa_applications_describe", map[string]any{"application": "notes-app"})
	instance := find(described, "instance")
	if instance == "" {
		t.Fatalf("describe: %s", text(described))
	}
	commands, _ := c.tool("oa_applications_commands_list", map[string]any{"application": "notes-app", "instance": instance})
	if strings.Contains(text(commands), "note.") {
		t.Fatalf("an undeclared command is listed: %s", text(commands))
	}
	if read, isError := c.tool("oa_applications_command_call", map[string]any{"application": "notes-app", "instance": instance, "tool": "note.read", "arguments": map[string]any{"id": "1"}}); !isError {
		t.Fatalf("an undeclared command was called: %s", text(read))
	}
}
