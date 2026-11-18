package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// pageAssistOrigin is a Chromium extension origin in the exact form the person
// adds it.
const pageAssistOrigin = "chrome-extension://jfgfiigpkhlkbnfnbobbkinehhfdhndo"

// fixtureBrowserProfile writes a Chromium profile whose installed-extension
// record names pageAssistOrigin's extension, and makes this test binary read
// as Chrome with that profile, so the runtime's question names the extension
// through its production reader. signed makes the test binary's signature
// read as Chrome's signer; unsigned, it is a program named like Chrome.
func fixtureBrowserProfile(t *testing.T, signed bool) {
	t.Helper()
	root := t.TempDir()
	id := strings.TrimPrefix(pageAssistOrigin, "chrome-extension://")
	// The browser records the folder in this platform's spelling.
	folder := strings.ReplaceAll(filepath.Join(id, "1.0.0_0"), `\`, `\\`)
	writeStateFile(t, filepath.Join(root, "Default", "Secure Preferences"),
		`{"extensions":{"settings":{"`+id+`":{"path":"`+folder+`","manifest":{"name":"__MSG_extName__","default_locale":"en"}}}}}`)
	writeStateFile(t, filepath.Join(root, "Default", "Extensions", id, "1.0.0_0", "_locales", "en", "messages.json"),
		`{"extName":{"message":"Page Assist"}}`)
	self := testProgram(t)
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(self), filepath.Ext(self)))
	knownBrowsers[stem] = browser{name: "Chrome", kind: browserChromium, signers: []string{"Google LLC"}}
	savedVerified := verifiedBrowser
	if signed {
		verifiedBrowser = func(b browser, _ asks.Publisher) bool { return b.name == "Chrome" }
	}
	clearExtensionTitles(t)
	savedRoots := browserProfileRoots
	browserProfileRoots = func(b browser) []string {
		if b.name == "Chrome" {
			return []string{root}
		}
		return nil
	}
	t.Cleanup(func() {
		delete(knownBrowsers, stem)
		browserProfileRoots = savedRoots
		verifiedBrowser = savedVerified
	})
}

// ollamaCall sends one request to address with the given headers and no key.
func ollamaCall(t *testing.T, method, address, path, body string, headers map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+address+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// The Ollama surface on the composed runtime in a test home (inference
// ruling 39). The setting starts off with the port free; SetOllama on makes
// the runtime answer Ollama's API on its standard address, where HEAD / and
// GET / say "Ollama is running" under the Host guard and the router reads a
// host at that address as the runtime's own window, why self. A browser
// extension's origin is refused until the person adds it; once added, a
// keyless /api/chat from it is the bound browser program's call, and its
// first-use question names the extension from the browser's record beside
// the browser. A web origin is refused before and after. Off releases the
// port and keeps the list, which the gateway window's own /api routes read.
func TestOllamaStandardPortAnswersOllamaClientsAndAddedExtensions(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("this platform cannot bind a loopback peer")
	}
	// Ollama's own address when nothing listens there; another port when
	// something does. A running Ollama is never stopped.
	standard := standardPortAddress
	if !portFree(standard) {
		standard = freeLoopbackPort(t)
		t.Logf("127.0.0.1:11434 is taken on this host; the standard window listens on %s", standard)
	}
	savedStandard, savedWait := standardPortAddress, gatewayQuestionWait
	standardPortAddress, gatewayQuestionWait = standard, 300*time.Millisecond
	t.Cleanup(func() { standardPortAddress, gatewayQuestionWait = savedStandard, savedWait })
	fixtureBrowserProfile(t, true)
	self := testProgram(t)

	engine := startGatewayEngine(t)
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	operator, err := fixtureMachine(t, options.endpoint).ResolveInferenceOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	read := func() iwire.OllamaState {
		t.Helper()
		state, err := operator.WithContext(ctx).Ollama()
		if err != nil || state.Outcome != iwire.ListOutcomePage {
			t.Fatalf("Ollama: %+v %v", state, err)
		}
		return state
	}
	set := func(state iwire.OllamaState, on bool, origins ...string) iwire.OllamaState {
		t.Helper()
		change, err := operator.WithContext(ctx).SetOllama(state.Revision, on, origins)
		if err != nil || change.Outcome != iwire.EditOutcomeApplied {
			t.Fatalf("SetOllama %v %v: %+v %v", on, origins, change, err)
		}
		return read()
	}

	state := read()
	if state.StandardPort || state.Listening || !state.PortFree || len(state.ExtensionOrigins) != 0 {
		t.Fatalf("the default setting: %+v", state)
	}
	// A web origin is never accepted into the list.
	for _, bad := range []string{"https://example.com", "http://127.0.0.1:3000", "chrome-extension://*", pageAssistOrigin + "/"} {
		if change, err := operator.WithContext(ctx).SetOllama(state.Revision, true, []string{bad}); err != nil || change.Outcome != iwire.EditOutcomeInvalid || change.Reason != "extension_origins" {
			t.Fatalf("SetOllama with %q: %+v %v", bad, change, err)
		}
	}
	if change, err := operator.WithContext(ctx).SetOllama("ollama-v1:stale", true, nil); err != nil || change.Outcome != iwire.EditOutcomeConflict || change.Revision != state.Revision {
		t.Fatalf("SetOllama at a stale revision: %+v %v", change, err)
	}

	state = set(state, true)
	if !state.StandardPort || !state.Listening || state.PortFree {
		t.Fatalf("after the switch: %+v", state)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		code, body := ollamaCall(t, method, standard, "/", "", nil)
		if want := map[string]string{http.MethodGet: "Ollama is running", http.MethodHead: ""}[method]; code != http.StatusOK || body != want {
			t.Fatalf("%s / on the standard address: %d %q", method, code, body)
		}
	}
	if code, body := ollamaCall(t, http.MethodGet, standard, "/", "", map[string]string{"Host": "attacker.example:11434"}); code != http.StatusForbidden {
		t.Fatalf("GET / under a rebound name: %d %q", code, body)
	}
	if code, body := ollamaCall(t, http.MethodGet, standard, "/v1/models", "", map[string]string{"Authorization": "Bearer any"}); code != http.StatusNotFound {
		t.Fatalf("/v1 on the standard address: %d %s", code, body)
	}
	if code, body := ollamaCall(t, http.MethodGet, standard, "/api/tags", "", nil); code != http.StatusOK || !strings.Contains(body, `"models"`) {
		t.Fatalf("/api/tags on the standard address: %d %s", code, body)
	}

	// The router does not read the runtime's own address: a host there
	// reads up=false with why self. The built-in Ollama host is there when
	// the standard address is Ollama's own; otherwise one is added there.
	hosts, err := operator.WithContext(ctx).Hosts()
	if err != nil || hosts.Outcome != iwire.ListOutcomePage {
		t.Fatalf("hosts: %+v %v", hosts, err)
	}
	selfHost := ""
	for _, h := range hosts.Hosts {
		if h.Entry.Base == "http://"+standard {
			selfHost = h.Entry.Name
		}
	}
	if selfHost == "" {
		selfHost = "ollama"
		change, err := operator.WithContext(ctx).AddHost(hosts.Revision, iwire.HostEntry{Name: selfHost, Kind: "ollama", Base: "http://" + standard})
		if err != nil || change.Outcome != iwire.EditOutcomeApplied {
			t.Fatalf("add a host at the standard address: %+v %v", change, err)
		}
	}
	hostWhy := func() string {
		hosts, err := operator.WithContext(ctx).Hosts()
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hosts.Hosts {
			if h.Entry.Name == selfHost {
				if h.Up {
					return "up"
				}
				return h.Why
			}
		}
		return "absent"
	}
	var why string
	eventually(t, 30*time.Second, "the router reads the standard address as self", func() bool { why = hostWhy(); return why == "self" })

	chat := `{"model":"fixture-chat:1b","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	webOrigin := map[string]string{"Origin": "https://attacker.example"}
	extension := map[string]string{"Origin": pageAssistOrigin}
	refusedOrigin := func(when string, headers map[string]string) {
		t.Helper()
		code, body := ollamaCall(t, http.MethodPost, standard, "/api/chat", chat, headers)
		if code != http.StatusForbidden || !strings.Contains(body, "does not answer web pages") {
			t.Fatalf("%s: %d %s", when, code, body)
		}
	}
	refusedOrigin("an extension not yet added", extension)
	refusedOrigin("a web origin", webOrigin)
	if chats := engine.chats(t); chats != 0 {
		t.Fatalf("a refused origin reached the model server %d times", chats)
	}
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, self) {
			t.Fatalf("a refused origin admitted a question: %+v", q)
		}
	}

	state = set(state, true, pageAssistOrigin)
	if len(state.ExtensionOrigins) != 1 || state.ExtensionOrigins[0] != pageAssistOrigin {
		t.Fatalf("the added origin: %+v", state)
	}
	refusedOrigin("a web origin once an extension is added", webOrigin)
	if code, body := ollamaCall(t, http.MethodGet, standard, "/", "", extension); code != http.StatusOK || body != "Ollama is running" {
		t.Fatalf("the added extension's probe: %d %q", code, body)
	}
	// Before the browser holds complete, the extension's call is refused and
	// admits one first-use question about the browser program, which names
	// the extension from the browser's record and is the person's to answer.
	if code, body := ollamaCall(t, http.MethodPost, standard, "/api/chat", chat, extension); code != http.StatusForbidden || !strings.Contains(body, "rights:not_granted") {
		t.Fatalf("the added extension before a complete rule: %d %s", code, body)
	}
	var question string
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, self) {
			if question != "" {
				t.Fatalf("two questions about the browser: %s and %s", question, q.ID)
			}
			question = q.ID
			if q.Asker != "Page Assist in Chrome" {
				t.Fatalf("the question's asker %q, want Page Assist in Chrome", q.Asker)
			}
		}
	}
	if question == "" {
		t.Fatal("the extension's refusal admitted no first-use question")
	}
	asksOperator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	content, err := asksOperator.ReadQuestionContentContext(ctx, question)
	if err != nil || content.Content == nil {
		t.Fatalf("read question %s: %+v %v", question, content, err)
	}
	pinned, ok := asks.ExtensionDisplayOf(content.Content.Slots)
	if !ok || pinned != (asks.ExtensionDisplay{Origin: pageAssistOrigin, Title: "Page Assist", Browser: "Chrome"}) {
		t.Fatalf("the question pins %+v (%v) from slots %v", pinned, ok, content.Content.Slots)
	}
	if target := content.Content.Permission.Targets[0]; !oasetup.SamePrograms(target.Program, self) || target.Action != "abstraction.inference/complete" {
		t.Fatalf("the question's target %+v, want the browser program's complete", target)
	}
	setCompleteRule(t, options.endpoint, self, "lmstudio", true)
	if code, body := ollamaCall(t, http.MethodPost, standard, "/api/chat", chat, extension); code != http.StatusOK || !strings.Contains(body, "Hello through the runtime") {
		t.Fatalf("the added extension with a complete rule: %d %s", code, body)
	}
	refusedOrigin("a web origin after the browser holds complete", webOrigin)
	if chats := engine.chats(t); chats != 1 {
		t.Fatalf("the model server answered %d chats, want the extension's one", chats)
	}

	// Off releases the port and keeps the extension list; the router reads
	// the address again.
	state = set(state, false, pageAssistOrigin)
	if state.StandardPort || state.Listening || !state.PortFree || len(state.ExtensionOrigins) != 1 {
		t.Fatalf("after the switch is off: %+v", state)
	}
	if listening(standard) {
		t.Fatalf("%s still accepts connections", standard)
	}
	eventually(t, 30*time.Second, "the router reads the standard address again", func() bool { why = hostWhy(); return why != "self" })
	// The gateway window's own /api routes admit the same extension.
	if code, body := ollamaCall(t, http.MethodGet, options.gateway, "/", "", extension); code != http.StatusOK || body != "Ollama is running" {
		t.Fatalf("the window's root for the added extension: %d %q", code, body)
	}
	// A damaged setting reads as the defaults at its revision, admitting no
	// extension, and SetOllama at that revision repairs it.
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceStandardPortFile), "{not json")
	damaged := read()
	if damaged.Revision == "" || damaged.StandardPort || len(damaged.ExtensionOrigins) != 0 || !strings.HasPrefix(damaged.Why, "setting:") {
		t.Fatalf("a damaged setting: %+v", damaged)
	}
	if code, body := ollamaCall(t, http.MethodGet, options.gateway, "/", "", extension); code != http.StatusForbidden {
		t.Fatalf("an extension while the setting is damaged: %d %q", code, body)
	}
	if repaired := set(damaged, false, pageAssistOrigin); len(repaired.ExtensionOrigins) != 1 || repaired.Why != "" {
		t.Fatalf("the repaired setting: %+v", repaired)
	}
}

func TestStandardPortStopJoinsWindowAndChangeRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	waitFor := func(reached func() bool, phase string) {
		t.Helper()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for !reached() {
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", phase, ctx.Err())
			}
		}
	}
	previousAddress := standardPortAddress
	address := freeLoopbackPort(t)
	standardPortAddress = address
	t.Cleanup(func() { standardPortAddress = previousAddress })
	base := "http://" + address

	dir := t.TempDir()
	rights := testRights(t, dir)
	if err := rights.install(iwire.ResourceActions, nil); err != nil {
		t.Fatal(err)
	}
	caller := inference.Subject{Account: rights.owner, Program: rights.operators[1]}
	if err := rights.policy.Set(rwire.Subject{Account: caller.Account, Program: caller.Program}, inference.ActionHostManage, credentials.ResourceAccount, true); err != nil {
		t.Fatal(err)
	}
	port := &standardPortControl{path: filepath.Join(dir, inferenceStandardPortFile), report: func(err error) { t.Log(err) }}
	operator := &inferenceOperator{standardPort: port, credentials: &runtimeCredentials{runtimeRights: rights}, report: port.report}
	initial := operator.Ollama(ctx, caller)
	if initial.Outcome != iwire.ListOutcomePage || initial.Revision == "" || initial.StandardPort || initial.Listening {
		t.Fatalf("initial standard-port state: %+v", initial)
	}
	t.Cleanup(port.stop)

	entered, canceled, releaseRequest := make(chan struct{}), make(chan struct{}), make(chan struct{})
	port.open = func(addr string) (*gateway.Window, error) {
		return gateway.Listen(addr, gateway.Config{
			Account: rights.owner, Chat: &inference.Provider{}, APIOnly: true, ExtensionOrigins: port.extensionOrigins,
			Bind: func(net.Conn, time.Time) (gateway.Bound, error) { return foundingBound{subject: caller}, nil },
			Keys: func(context.Context, inference.Subject, string) (gateway.Grant, string) {
				return gateway.Grant{}, gateway.KeyWrongProgram
			},
			Models: func(req context.Context, _ inference.Subject) ([]string, error) {
				close(entered)
				<-req.Done()
				close(canceled)
				select {
				case <-releaseRequest:
				case <-ctx.Done():
				}
				return nil, nil
			},
		})
	}
	host := router.Ollama(base)
	routes := router.New(host)
	routes.SetSelf(port.self)
	type refreshResult struct {
		err   error
		hosts []router.HostState
	}
	refreshes, releaseRefresh := make(chan refreshResult, 2), make(chan struct{})
	var passes atomic.Int32
	port.changed = func() {
		pass := passes.Add(1)
		routes.SetHosts(host)
		err := routes.SurveyContext(ctx)
		hosts, _, _, _, _ := routes.Residency(false)
		select {
		case refreshes <- refreshResult{err: err, hosts: hosts}:
		case <-ctx.Done():
		}
		if pass == 2 {
			select {
			case <-releaseRefresh:
			case <-ctx.Done():
			}
		}
	}
	waitRefresh := func(wantSelf bool) {
		t.Helper()
		select {
		case got := <-refreshes:
			if got.err != nil || len(got.hosts) != 1 || (got.hosts[0].Why == router.WhySelf) != wantSelf {
				t.Fatalf("router self=%t: %+v (%v)", wantSelf, got.hosts, got.err)
			}
		case <-ctx.Done():
			t.Fatal("the port change did not refresh the router")
		}
	}
	on := operator.SetOllama(ctx, caller, initial.Revision, true, []string{pageAssistOrigin})
	if on.Outcome != iwire.EditOutcomeApplied || port.heldAddress() != address || !port.self(base) {
		t.Fatalf("open standard port: %+v at %q", on, port.heldAddress())
	}
	waitRefresh(true)
	retiring := port.window
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/tags", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", pageAssistOrigin)
	requestDone := make(chan error, 1)
	go func() {
		reply, err := (&http.Client{Transport: transport}).Do(req)
		if err == nil {
			err = reply.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-entered:
	case err := <-requestDone:
		t.Fatalf("extension request did not reach the handler: %v", err)
	case <-ctx.Done():
		t.Fatal("extension request did not start")
	}

	origins := []string{pageAssistOrigin, "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	editCtx, cancelEdit := context.WithCancel(ctx)
	defer cancelEdit()
	off := make(chan iwire.OllamaChange, 1)
	go func() { off <- operator.SetOllama(editCtx, caller, on.Revision, false, origins) }()
	select {
	case <-canceled:
	case change := <-off:
		t.Fatalf("switch off returned before canceling the handler: %+v", change)
	case <-ctx.Done():
		t.Fatal("switch off did not cancel the handler")
	}
	select {
	case err := <-requestDone:
		if err == nil {
			t.Fatal("the client received a reply while the handler was still held")
		}
	case <-ctx.Done():
		t.Fatal("switch off did not close the client connection")
	}
	waitFor(func() bool { return !port.self(base) }, "the released listener to leave the router self check")
	cancelEdit()
	check, endCheck := context.WithCancel(ctx)
	endCheck()
	if err := port.recheck(check); !errors.Is(err, context.Canceled) {
		t.Fatalf("retiring window missing from recheck: %v", err)
	}
	selection := operator.Ollama(ctx, caller)
	if selection.StandardPort || selection.Revision == on.Revision || !slices.Equal(selection.ExtensionOrigins, origins) {
		t.Fatalf("off setting was not durable before retirement: %+v", selection)
	}
	stopped := make(chan struct{})
	go func() { port.stop(); close(stopped) }()
	waitFor(func() bool {
		port.mu.Lock()
		defer port.mu.Unlock()
		return port.stopDone != nil
	}, "the controller stop seal")
	if got := operator.SetOllama(ctx, caller, selection.Revision, true, nil); got.Outcome != iwire.EditOutcomeUnavailable {
		t.Fatalf("post-seal edit: %+v", got)
	}
	port.mu.Lock()
	retained := port.window == retiring && retiring.checking && !retiring.finished()
	port.mu.Unlock()
	if !retained {
		t.Fatal("stop dropped the old window while an ordinary handler held it")
	}
	select {
	case change := <-off:
		t.Fatalf("switch off returned before old handler exit: %+v", change)
	case <-stopped:
		t.Fatal("stop returned before old handler exit")
	default:
	}
	close(releaseRequest)
	waitRefresh(false)
	select {
	case change := <-off:
		if change.Outcome != iwire.EditOutcomeApplied || change.Revision != selection.Revision {
			t.Fatalf("admitted switch off: %+v", change)
		}
	case <-ctx.Done():
		t.Fatal("switch off waited for the router observer")
	}
	select {
	case <-stopped:
		t.Fatal("stop returned before the admitted router refresh ended")
	default:
	}
	close(releaseRefresh)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("stop did not join the router refresh")
	}
	after := operator.Ollama(ctx, caller)
	if after.Outcome != iwire.ListOutcomePage || after.StandardPort || after.Listening || after.Revision != selection.Revision || !slices.Equal(after.ExtensionOrigins, origins) || !slices.Equal(port.extensionOrigins(), origins) || port.heldAddress() != "" || passes.Load() != 2 {
		t.Fatalf("stopped standard port: %+v with %d router refreshes", after, passes.Load())
	}
	if err := port.recheck(check); err != nil {
		t.Fatalf("stop kept a retired window in the recheck list: %v", err)
	}
}

// Any local program can send an added extension's Origin header. A program
// that reads as Chrome by its file name and has no verified Chrome signature
// is refused as itself on the composed runtime: its first-use question names
// the program and pins no extension display, and the browser's record of the
// extension is not shown for it (inference ruling 39, security review).
func TestExtensionOriginFromAnUnverifiedBrowserNamesTheProgram(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("this platform cannot bind a loopback peer")
	}
	savedWait := gatewayQuestionWait
	gatewayQuestionWait = 300 * time.Millisecond
	t.Cleanup(func() { gatewayQuestionWait = savedWait })
	fixtureBrowserProfile(t, false)
	self := testProgram(t)

	engine := startGatewayEngine(t)
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	operator, err := fixtureMachine(t, options.endpoint).ResolveInferenceOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := operator.WithContext(ctx).Ollama()
	if err != nil || state.Outcome != iwire.ListOutcomePage {
		t.Fatalf("Ollama: %+v %v", state, err)
	}
	if change, err := operator.WithContext(ctx).SetOllama(state.Revision, false, []string{pageAssistOrigin}); err != nil || change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("SetOllama: %+v %v", change, err)
	}

	chat := `{"model":"fixture-chat:1b","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	if code, body := ollamaCall(t, http.MethodPost, options.gateway, "/api/chat", chat, map[string]string{"Origin": pageAssistOrigin}); code != http.StatusForbidden || !strings.Contains(body, "rights:not_granted") {
		t.Fatalf("the unverified program's call: %d %s", code, body)
	}
	var question string
	for _, q := range pendingFirstUse(t, options) {
		if oasetup.SamePrograms(q.About, self) {
			question = q.ID
			if strings.Contains(q.Asker, "Page Assist") || strings.Contains(q.Asker, " in Chrome") {
				t.Fatalf("the unverified program's question names %q", q.Asker)
			}
		}
	}
	if question == "" {
		t.Fatal("the unverified program's refusal admitted no first-use question")
	}
	asksOperator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	content, err := asksOperator.ReadQuestionContentContext(ctx, question)
	if err != nil || content.Content == nil {
		t.Fatalf("read question %s: %+v %v", question, content, err)
	}
	if pinned, ok := asks.ExtensionDisplayOf(content.Content.Slots); ok {
		t.Fatalf("the unverified program's question pins %+v", pinned)
	}
	if engine.chats(t) != 0 {
		t.Fatal("the refused call reached the model server")
	}
}
