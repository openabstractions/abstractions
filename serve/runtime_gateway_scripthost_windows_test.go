//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// inboxCurl is Windows' own curl.exe, skipping when this Windows has none.
func inboxCurl(t *testing.T) string {
	t.Helper()
	path := filepath.Join(os.Getenv("SystemRoot"), `System32\curl.exe`)
	if _, err := os.Stat(path); err != nil {
		t.Skipf("no inbox curl.exe: %v", err)
	}
	return path
}

// verifiedPublisher is the publisher evidence the runtime records for the
// program file at path (ASK-A6).
func verifiedPublisher(t *testing.T, path string) asks.Publisher {
	t.Helper()
	code, _, err := identity.VerifyFile(path, nil)
	if err != nil {
		t.Fatalf("verify %s: %v", path, err)
	}
	return asks.CodePublisher(code)
}

// questionRecord reads question id through the operator, as the Panel and the
// popup read it, and rebuilds the record the answerer rule reads: its
// first-use permission and the publisher evidence recorded at admission.
func questionRecord(t *testing.T, options runtimeFlags, id string) asks.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	read, err := operator.ReadAttributedQuestionContext(ctx, id)
	if err != nil || read.Question.Outcome.String() != "found" || read.Question.Record == nil {
		t.Fatalf("read question %s: %+v %v", id, read, err)
	}
	q := read.Question
	program, action, resource, ok := asks.FirstUse(q.Record.Key, q.Record.About, q.Record.Text)
	if !ok {
		t.Fatalf("question %s is no first-use question: %+v", id, q.Record)
	}
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: options.owner(t), Program: program, Action: action, Resource: resource})
	if err != nil {
		t.Fatal(err)
	}
	return asks.Record{ID: id, Key: q.Record.Key, About: q.Record.About, Text: q.Record.Text, Options: q.Record.Options, Permission: &permission,
		Publisher: q.Publisher, PublisherTrusted: q.PublisherTrusted, ProgramDescription: q.ProgramDescription, ProgramOriginalName: q.ProgramOriginalName}
}

func (options runtimeFlags) owner(t *testing.T) string {
	t.Helper()
	who, _, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	account, err := who.Account()
	if err != nil {
		t.Fatal(err)
	}
	return account
}

// Architect ruling 40 (2026-11-24), point 2: Windows' curl.exe and a
// signed python.exe calling the runtime gateway's /api are each asked once,
// never allowed silently: the call is refused for want of its question, and
// a repeated call names the same one. Each question is about using a model
// on the local server, records the host's verified publisher, reads as the
// person's alone (asks.PersonOnly, the rule the responder doors and the
// answerer check apply first) and carries the script-host warning naming
// the host.
func TestGatewayScriptHostsAreAskedOfThePersonOnly(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	curl := inboxCurl(t)
	pythonExe, pythonArgs, python := scriptPython(t)
	wait := gatewayQuestionWait
	gatewayQuestionWait = 200 * time.Millisecond
	t.Cleanup(func() { gatewayQuestionWait = wait })
	engine := startGatewayEngine(t)
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	url := "http://" + options.gateway + "/api/chat"
	call := func(cmd *exec.Cmd) string {
		cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v\n%s", cmd.Path, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	callers := []struct {
		name, program, host string
		run                 func() string
	}{
		{"curl", curl, "curl", func() string {
			return call(exec.Command(curl, "-s", "--noproxy", "*", "-o", "NUL", "-w", "%{http_code}", "-X", "POST", "-H", "Content-Type: application/json", "--data-raw", gatewayChatBody, url))
		}},
		{"python", python, "Python", func() string {
			script := "import sys,urllib.request,urllib.error\n" +
				"r=urllib.request.Request(sys.argv[1],data=sys.argv[2].encode(),headers={'Content-Type':'application/json'})\n" +
				"try:\n print(urllib.request.urlopen(r,timeout=60).status)\n" +
				"except urllib.error.HTTPError as e:\n print(e.code)\n"
			return call(exec.Command(pythonExe, append(pythonArgs, "-c", script, url, gatewayChatBody)...))
		}},
	}
	for _, c := range callers {
		for attempt := range 2 {
			if status := c.run(); status != "403" {
				t.Fatalf("%s call %d before any answer: status %s, want 403", c.name, attempt+1, status)
			}
		}
		var asked []asks.Record
		for _, q := range pendingFirstUse(t, options) {
			if oasetup.SamePrograms(q.About, c.program) {
				asked = append(asked, questionRecord(t, options, q.ID))
			}
		}
		if len(asked) != 1 {
			t.Fatalf("%s: %d pending questions, want one: %+v", c.name, len(asked), asked)
		}
		record := asked[0]
		target := record.Permission.Targets[0]
		if target.Action != inference.ActionComplete || target.Resource != inference.ResourceHost("lmstudio") {
			t.Fatalf("%s was asked %s on %s", c.name, target.Action, target.Resource)
		}
		want := verifiedPublisher(t, c.program)
		if !want.Trusted || record.Publisher != want.Subject || !record.PublisherTrusted || record.ProgramOriginalName != want.OriginalName {
			t.Fatalf("%s's question records publisher %q trusted=%t original %q, want %+v", c.name, record.Publisher, record.PublisherTrusted, record.ProgramOriginalName, want)
		}
		if !asks.PersonOnly(record) {
			t.Fatalf("%s's question is answerable by an assistant", c.name)
		}
		evidence := asks.Publisher{Subject: record.Publisher, Trusted: record.PublisherTrusted, Description: record.ProgramDescription, OriginalName: record.ProgramOriginalName}
		question, sentence, ok := asks.ScriptHostWarning(target.Program, evidence)
		if !ok || question != "Allow any script that runs "+c.host+" to use your models?" || sentence != "This covers every "+c.host+" script, including ones you run later." {
			t.Fatalf("%s's question carries %q %q", c.name, question, sentence)
		}
	}
	if chats := engine.chats(t); chats != 0 {
		t.Fatalf("a script host reached the engine %d times before any answer", chats)
	}
}

// Ruling 40: an enrolled assistant answers neither script host's model
// question, through the answerer check ListAnswerable and the responder's
// Answer apply, while it still answers the same question about an ordinary
// signed program. The person's Allow on the script host's question lasts
// (ruling 31): its rule carries no expiry.
func TestAnAssistantCannotAnswerAScriptHostModelQuestion(t *testing.T) {
	curl := inboxCurl(t)
	_, _, python := scriptPython(t)
	notepad := filepath.Join(os.Getenv("SystemRoot"), `System32\notepad.exe`)
	if _, err := os.Stat(notepad); err != nil {
		t.Skipf("no inbox notepad.exe: %v", err)
	}
	f := newAnswererFixture(t)
	serveFixtureHostBinding(t, f.a.rights.policy)
	if edit := f.enroll(t, f.answerer); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("enroll the assistant: %v", edit.Outcome)
	}
	ask := func(program string) asks.Record {
		t.Helper()
		publisher := verifiedPublisher(t, program)
		if !publisher.Trusted {
			t.Skipf("%s carries no trusted signature here", program)
		}
		subject := rwire.Subject{Account: f.answerer.Account, Program: program}
		f.a.admitFirstUse(context.Background(), subject, func() asks.Publisher { return publisher }, inference.ActionComplete, "host:lemonade")
		entries, _, err := f.a.book.ApplicationHistoryScoped()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if p, action, _, ok := asks.FirstUse(e.Record.Key, e.Record.About, e.Record.Text); ok && e.Record.Pending() && oasetup.SamePrograms(p, program) && action == inference.ActionComplete {
				return e.Record
			}
		}
		t.Fatalf("no pending question for %s", program)
		return asks.Record{}
	}
	for _, program := range []string{curl, python} {
		q := ask(program)
		if f.answerable(f.me(), q, "allow") || f.answerable(f.me(), q, "refuse") {
			t.Errorf("the enrolled assistant is offered %s's model question", program)
		}
		if outcome, _ := f.answer(f.me(), q.ID, "allow"); outcome != "forbidden" {
			t.Errorf("the enrolled assistant answered %s's model question: %s", program, outcome)
		}
	}
	ordinary := ask(notepad)
	if asks.PersonOnly(ordinary) || f.answerable(f.me(), ordinary, "allow") {
		t.Fatal("the ordinary signed program's permission question left the person")
	}

	// The person answers the script host's question; the Allow lasts.
	q := ask(curl)
	if _, _, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if edit, err := f.a.applyOperatorAllow(context.Background(), f.panel, f.revision(t), q.ID, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's Allow: %+v %v", edit, err)
	}
	subject := rwire.Subject{Account: f.answerer.Account, Program: q.Permission.Targets[0].Program}
	read := f.a.rights.policy.ReadRule(subject, inference.ActionComplete, "host:lemonade")
	if read.Record == nil || !read.Record.Rule.Permit || read.Record.Expires != "" {
		t.Fatalf("the person's Allow on curl.exe: %+v", read)
	}
	f.advance(400 * 24 * time.Hour)
	if got := f.decide(subject, inference.ActionComplete, "host:lemonade"); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("curl.exe's Allow a year later reads %s", got)
	}
}

// Architect ruling 40 addendum (2026-11-24), point 1: an elevated python.exe
// calling the runtime gateway's /api gets ruling 40's person-only question
// carrying the warning; the elevated-callers default no longer covers a
// script host's model use. Elevating a real token needs UAC, which no test
// may raise: the runtime's own elevation classifier (runtimeRights
// .peerElevated) is the one injection, as the elevated-callers tests make
// it, and reads every bound peer elevated. The binding, the policy, the
// default, the asks Book and the gateway are the runtime's own, and the
// classifier is seen to read the Python peer. The gateway's loopback binding
// proves its user below the kernel rung the elevated-callers class requires;
// TestNativeElevatedScriptHostModelUseIsAskedOfThePersonOnly proves the
// default's carve-out on the native route, where the class applies.
func TestGatewayElevatedScriptHostIsAskedOfThePersonOnly(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	pythonExe, pythonArgs, python := scriptPython(t)
	wait := gatewayQuestionWait
	gatewayQuestionWait = 200 * time.Millisecond
	t.Cleanup(func() { gatewayQuestionWait = wait })
	var classified atomic.Int64
	engine := startGatewayEngine(t)
	options := startGatewayFixtureWith(t, engine.home, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.peerElevated = func(peer *identity.Peer) bool {
				if path, _ := peer.Path.Get(); oasetup.SamePrograms(path, python) {
					classified.Add(1)
				}
				return true
			}
		}
	})
	gatewayProductReady(t, options, engine)
	url := "http://" + options.gateway + "/api/chat"
	script := "import sys,urllib.request,urllib.error\n" +
		"r=urllib.request.Request(sys.argv[1],data=sys.argv[2].encode(),headers={'Content-Type':'application/json'})\n" +
		"try:\n print(urllib.request.urlopen(r,timeout=60).status)\n" +
		"except urllib.error.HTTPError as e:\n print(e.code)\n"
	for attempt := range 2 {
		cmd := exec.Command(pythonExe, append(pythonArgs, "-c", script, url, gatewayChatBody)...)
		cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("python: %v\n%s", err, out)
		}
		if status := strings.TrimSpace(string(out)); status != "403" {
			t.Fatalf("elevated python call %d: status %s, want 403", attempt+1, status)
		}
	}
	if classified.Load() == 0 {
		t.Fatal("the elevation classifier never read the Python peer")
	}
	var asked []asks.Record
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, python) {
			asked = append(asked, questionRecord(t, options, q.ID))
		}
	}
	if len(asked) != 1 {
		t.Fatalf("%d pending questions for the elevated Python, want one: %+v", len(asked), asked)
	}
	record := asked[0]
	target := record.Permission.Targets[0]
	if target.Action != inference.ActionComplete || target.Resource != inference.ResourceHost("lmstudio") {
		t.Fatalf("the elevated Python was asked %s on %s", target.Action, target.Resource)
	}
	if !asks.PersonOnly(record) {
		t.Fatal("the elevated Python's question is answerable by an assistant")
	}
	evidence := asks.Publisher{Subject: record.Publisher, Trusted: record.PublisherTrusted, Description: record.ProgramDescription, OriginalName: record.ProgramOriginalName}
	question, sentence, ok := asks.ScriptHostWarning(target.Program, evidence)
	if !ok || question != "Allow any script that runs Python to use your models?" || sentence != "This covers every Python script, including ones you run later." {
		t.Fatalf("the elevated Python's question carries %q %q", question, sentence)
	}
	if chats := engine.chats(t); chats != 0 {
		t.Fatalf("an elevated script host reached the engine %d times before any answer", chats)
	}
}

// nativeChatClientEnv turns the test binary into a native chat@1 client of
// the inference endpoint it names: one Start, then the admission's outcome
// and reason on one line.
const nativeChatClientEnv = "OA_TEST_NATIVE_CHAT_CLIENT"

func nativeChatClientMain(endpoint string) int {
	admission, err := iwire.NewChatClient(listen.FrameClient{Endpoint: endpoint}.WithDefaults(time.Minute, inferenceservice.MaxFrameBytes)).Start(iwire.Request{
		Model: "fixture-chat:1b", Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hi"}}}}})
	if err != nil {
		fmt.Printf("error %v\n", err)
		return 0
	}
	fmt.Printf("%s %s\n", admission.Outcome, admission.Reason)
	return 0
}

// selfAllowClientEnv turns the test binary into a program trying to give
// itself model use on the runtime it names: it adds a model server through
// the inference operator, an edit that writes complete on that server for its
// caller (INF-H3, RIGHTS-O17), and prints the edit's outcome and reason.
const selfAllowClientEnv = "OA_TEST_SELF_ALLOW_CLIENT"

// selfAllowHost is the model server selfAllowClientMain adds.
const selfAllowHost = "lemonade"

func selfAllowClientMain(endpoint string) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	binding, err := client.New(endpoint).ResolveService(ctx, client.InferenceOperatorContract, client.Requirements{})
	if err != nil {
		fmt.Println("resolve", err)
		return 0
	}
	operator := iwire.NewOperatorClient(binding.Transport())
	// The registry's revision moves while the runtime surveys its servers;
	// a conflict reads it again.
	for range 10 {
		hosts, err := operator.WithContext(ctx).Hosts()
		if err != nil {
			fmt.Println("hosts", err)
			return 0
		}
		added, err := operator.WithContext(ctx).AddHost(hosts.Revision, iwire.HostEntry{Name: selfAllowHost, Kind: selfAllowHost, Base: "http://127.0.0.1:9", Profiles: []string{"chat"}})
		if err != nil {
			fmt.Println("add", err)
			return 0
		}
		if added.Outcome != iwire.EditOutcomeConflict {
			fmt.Println(added.Outcome, added.Reason)
			return 0
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("conflict")
	return 0
}

// Architect ruling 40 addendum (2026-11-24), point 1, on the native route the
// elevated-callers class reads: a program named python.exe, a script host by
// identity's reviewed list, starting a chat over the runtime's own inference
// pipe while its token reads elevated is refused rights:not_granted, and its
// one question is person-only and carries the warning. Before the addendum
// the default permitted it silently. Elevating a real token needs UAC, which
// no test may raise: the runtime's elevation classifier
// (runtimeRights.peerElevated) is the one injection and reads only this
// python.exe elevated. Every elevated decision for it is logged by the
// runtime as an admission; none is for model use.
func TestNativeElevatedScriptHostModelUseIsAskedOfThePersonOnly(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	python := copyTestBinaryTo(t, t.TempDir(), "python")
	var classified atomic.Int64
	engine := startGatewayEngine(t)
	options := startGatewayFixtureWith(t, engine.home, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.peerElevated = func(peer *identity.Peer) bool {
				path, _ := peer.Path.Get()
				if !oasetup.SamePrograms(path, python) {
					return false
				}
				classified.Add(1)
				return true
			}
			// The test's own edits stand in for the Panel window's;
			// python.exe's never do.
			r.operatorDirect = func(peer *identity.Peer) bool {
				path, _ := peer.Path.Get()
				return !oasetup.SamePrograms(path, python)
			}
		}
	})
	gatewayProductReady(t, options, engine)
	endpoint, err := inferenceEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		cmd := exec.Command(python, "-test.run=^$")
		cmd.Env = append(os.Environ(), nativeChatClientEnv+"="+endpoint)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("native client: %v\n%s", err, out)
		}
		if got := strings.TrimSpace(string(out)); !strings.HasPrefix(got, "not_permitted rights:not_granted") {
			t.Fatalf("elevated python.exe start %d: %q, want not_permitted rights:not_granted", attempt+1, got)
		}
	}
	if classified.Load() == 0 {
		t.Fatal("the elevation classifier never read python.exe")
	}
	var asked []asks.Record
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, python) {
			asked = append(asked, questionRecord(t, options, q.ID))
		}
	}
	if len(asked) != 1 {
		t.Fatalf("%d pending questions for the elevated python.exe, want one: %+v", len(asked), asked)
	}
	record := asked[0]
	target := record.Permission.Targets[0]
	if target.Action != inference.ActionComplete || target.Resource != inference.ResourceHost("lmstudio") {
		t.Fatalf("the elevated python.exe was asked %s on %s", target.Action, target.Resource)
	}
	if !asks.PersonOnly(record) {
		t.Fatal("the elevated python.exe's question is answerable by an assistant")
	}
	evidence := asks.Publisher{Subject: record.Publisher, Trusted: record.PublisherTrusted, Description: record.ProgramDescription, OriginalName: record.ProgramOriginalName}
	question, sentence, ok := asks.ScriptHostWarning(target.Program, evidence)
	if !ok || question != "Allow any script that runs Python to use your models?" || sentence != "This covers every Python script, including ones you run later." {
		t.Fatalf("the elevated python.exe's question carries %q %q", question, sentence)
	}
	if chats := engine.chats(t); chats != 0 {
		t.Fatalf("an elevated script host reached the engine %d times before any answer", chats)
	}

	// The elevated python.exe cannot give itself model use through an edit
	// that writes its own complete rule: adding a model server is a request
	// the person confirms, since a script host is never the elevated
	// exemption's caller.
	cmd := exec.Command(python, "-test.run=^$")
	cmd.Env = append(os.Environ(), selfAllowClientEnv+"="+options.endpoint)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("self-allow client: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); !strings.HasPrefix(got, "forbidden pending:") {
		t.Fatalf("the elevated python.exe adding a model server: %q, want a pending request", got)
	}
	if got := decideAs(t, options, python, inference.ActionComplete, inference.ResourceHost(selfAllowHost)); got == "permitted" {
		t.Fatal("the elevated python.exe gave itself model use")
	}
	pending := false
	for _, q := range pendingFirstUse(t, options) {
		pending = pending || q.ID == record.ID
	}
	if !pending {
		t.Fatal("python.exe's question no longer waits for the person")
	}
}

// decideAs is the runtime's decision for program on action and resource,
// read through the rights operator as the person's window reads it.
func decideAs(t *testing.T, options runtimeFlags, program, action, resource string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	operator, err := client.New(options.endpoint).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	explained, err := operator.ExplainForContext(ctx, rightsclient.Subject{Account: options.owner(t), Program: program}, action, resource)
	if err != nil {
		t.Fatal(err)
	}
	return explained.Outcome.String()
}

// issueKeyMCP mints a key for program through the generated MCP projection
// of operator@1 IssueKey (inference api.MCPInvoke), the code the MCP tool
// runs, over the runtime's resolved operator binding.
func issueKeyMCP(t *testing.T, options runtimeFlags, program string) iwire.KeyIssued {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	binding, err := client.New(options.endpoint).ResolveService(ctx, client.InferenceOperatorContract, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	transport := binding.Transport()
	transport.Timeout = 30 * time.Second
	args, err := json.Marshal(map[string]string{"program": program, "credential": ""})
	if err != nil {
		t.Fatal(err)
	}
	out, err := iwire.MCPInvoke(transport, "abstraction.inference/operator@1", "IssueKey", args)
	if err != nil {
		t.Fatalf("IssueKey for %s: %v", program, err)
	}
	var result struct {
		Value struct {
			Outcome, Reason, Key string
			Record               *struct{ Program string }
		}
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("IssueKey result %s: %v", out, err)
	}
	v := result.Value
	issued := iwire.KeyIssued{Reason: v.Reason, Key: v.Key}
	if err := issued.Outcome.UnmarshalText([]byte(v.Outcome)); err != nil {
		t.Fatalf("IssueKey outcome %q: %v", v.Outcome, err)
	}
	if v.Record != nil {
		issued.Record = &iwire.LocalKey{Program: v.Record.Program}
	}
	return issued
}

// Architect ruling 40 addendum (2026-11-24), point 3: the generated MCP
// IssueKey, called by a program other than the Panel window, mints no key for
// Windows' curl.exe before the person answers: it raises one first-use
// question about curl.exe using a model, which only the person answers and
// which carries the script-host warning, and replies forbidden with
// pending:<id>. Once the person allows curl.exe, the same call mints the key,
// and its result repeats the warning. A key for an ordinary program is
// minted at once with no question and no warning.
func TestIssueKeyForAScriptHostAsksThePersonAndWarns(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	curl := inboxCurl(t)
	wait := keyQuestionWait
	keyQuestionWait = 200 * time.Millisecond
	t.Cleanup(func() { keyQuestionWait = wait })
	// The person's own edits through the command line stand in for the
	// Panel window; IssueKey's caller is never the Panel window.
	var panel atomic.Bool
	panel.Store(true)
	engine := startGatewayEngine(t)
	options := startGatewayFixtureWith(t, engine.home, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return panel.Load() }
		}
	})
	gatewayProductReady(t, options, engine)
	panel.Store(false)

	ordinary := copyTestBinary(t, "keyed-app")
	if issued := issueKeyMCP(t, options, ordinary); issued.Outcome != iwire.EditOutcomeApplied || issued.Key == "" || issued.Reason != "" {
		t.Fatalf("a key for an ordinary program: %+v", issued)
	}
	if pending := pendingFirstUse(t, options); len(pending) != 0 {
		t.Fatalf("a key for an ordinary program raised questions: %+v", pending)
	}

	// The Panel window's "Connect an app by address" is the person's own
	// action: its key for a script host is minted at once with the warning.
	node := copyTestBinaryTo(t, t.TempDir(), "node")
	panel.Store(true)
	issued := issueKeyMCP(t, options, node)
	panel.Store(false)
	if issued.Outcome != iwire.EditOutcomeApplied || issued.Key == "" || issued.Reason != "This covers every Node.js script, including ones you run later." {
		t.Fatalf("the Panel window's key for node.exe: %+v", issued)
	}
	if pending := pendingFirstUse(t, options); len(pending) != 0 {
		t.Fatalf("the Panel window's key for node.exe raised questions: %+v", pending)
	}

	var pendingID string
	for attempt := range 2 {
		issued := issueKeyMCP(t, options, curl)
		id, ok := strings.CutPrefix(issued.Reason, "pending:")
		if issued.Outcome != iwire.EditOutcomeForbidden || !ok || issued.Key != "" || issued.Record != nil {
			t.Fatalf("IssueKey for curl.exe %d before an answer: %+v", attempt+1, issued)
		}
		if pendingID != "" && id != pendingID {
			t.Fatalf("a repeated IssueKey asked again: %s then %s", pendingID, id)
		}
		pendingID = id
	}
	var asked []asks.Record
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, curl) {
			asked = append(asked, questionRecord(t, options, q.ID))
		}
	}
	if len(asked) != 1 || asked[0].ID != pendingID {
		t.Fatalf("pending questions about curl.exe %+v, want the one %s", asked, pendingID)
	}
	record := asked[0]
	target := record.Permission.Targets[0]
	if target.Action != inference.ActionComplete || target.Resource != inference.ResourceHost("lmstudio") {
		t.Fatalf("curl.exe's key asked %s on %s", target.Action, target.Resource)
	}
	if !asks.PersonOnly(record) {
		t.Fatal("curl.exe's key question is answerable by an assistant")
	}
	want := verifiedPublisher(t, curl)
	if record.Publisher != want.Subject || record.PublisherTrusted != want.Trusted {
		t.Fatalf("curl.exe's key question records publisher %q trusted=%t, want %+v", record.Publisher, record.PublisherTrusted, want)
	}
	evidence := asks.Publisher{Subject: record.Publisher, Trusted: record.PublisherTrusted, Description: record.ProgramDescription, OriginalName: record.ProgramOriginalName}
	question, sentence, ok := asks.ScriptHostWarning(target.Program, evidence)
	if !ok || question != "Allow any script that runs curl to use your models?" || sentence != "This covers every curl script, including ones you run later." {
		t.Fatalf("curl.exe's key question carries %q %q", question, sentence)
	}

	// The person's Allow writes the exact rule the question names.
	panel.Store(true)
	setCompleteRule(t, options.endpoint, curl, "lmstudio", true)
	panel.Store(false)
	issued = issueKeyMCP(t, options, curl)
	if issued.Outcome != iwire.EditOutcomeApplied || issued.Key == "" || issued.Record == nil || !oasetup.SamePrograms(issued.Record.Program, curl) {
		t.Fatalf("IssueKey for curl.exe after the person's Allow: %+v", issued)
	}
	if issued.Reason != "This covers every curl script, including ones you run later." {
		t.Fatalf("curl.exe's minted key repeats %q, want the warning", issued.Reason)
	}
}
