package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// syncOutputCalls are the synchronous calls that publish generated output:
// image@1 under output:image and speech@1 under output:speech, through the
// gateway window's routes.
var syncOutputCalls = []struct{ name, path, body, resource string }{
	{"image", "/v1/images/generations", `{"model":"gw-image-gen-model","prompt":"a lighthouse","n":1,"size":"512x512","response_format":"b64_json"}`, "output:image"},
	{"speech", "/v1/audio/speech", `{"model":"gw-speech-model","voice":"alloy","input":"hello","response_format":"wav"}`, "output:speech"},
}

// syncOutputApp starts an isolated runtime with the gateway window and one
// hosted image and speech host, and returns the runtime, the stand-in
// application (this test executable, calling through the window with its own
// key, the route OpenCode's image tool and Speak take) and its POST. The
// application holds no rule; complete permits the host when complete is true.
func syncOutputApp(t *testing.T, complete bool) (runtimeFlags, string, func(path, body string) (int, string)) {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("this platform cannot bind a loopback peer")
	}
	fixture := newGwChatFixture(t)
	options, _ := isolatedRuntime(t, isolatedRuntimeOptions{Gateway: true})
	hosts := fmt.Sprintf(`{"local":[],"hosted":[{"name":"gwhost","base":%q,"wire":%q,"credential":"gw-cred","profiles":["speech","image"]}]}`,
		fixture.server.URL, router.WireOpenAICompatible)
	for _, file := range []struct{ path, body string }{
		{filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n"},
		{filepath.Join(options.stateDir, "inference", inferenceHostsFile), hosts},
	} {
		writeStateFile(t, file.path, file.body)
	}
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- runRuntimeReadyAddress(ctx, options, func(address string) error { ready <- address; return nil })
	}()
	select {
	case options.gateway = <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		dumpGoroutines()
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	self := testProgram(t)
	self = filepath.Clean(self)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	out, diagnostics, err := runCredentialsWithRuntimeProof(t, gwFixtureSecret+"\n", append([]string{"add", "gw-cred", "--target", "127.0.0.1",
		"--for", inference.SpeechContract, "--for", inference.ImageContract, "--for", "abstraction.router/router@1",
		"--from-stdin", "--use-by", self}, endpoint...)...)
	requireUserScopeAdd(t, err, out+diagnostics)
	gwGrantWindowClient(t, options, self, "gw-cred")
	if complete {
		gwGrant(t, options, self, inference.ActionComplete, inference.ResourceHost("gwhost"))
	}
	out, err = runInference(t, append([]string{"key", "issue", "--for", self, "--credential", "gw-cred", "--json"}, endpoint...)...)
	if err != nil {
		requireUserScopeAdd(t, err, out)
	}
	var issued struct{ Key string }
	if err := json.Unmarshal([]byte(out), &issued); err != nil || !strings.HasPrefix(issued.Key, localKeyPrefix) {
		t.Fatalf("key issue: %v\n%s", err, out)
	}
	// A call held for its question waits at most the window's question wait
	// (INF-W10); the client's own deadline is longer. post runs on any
	// goroutine: a failed request reads as status 0 with the error.
	client := &http.Client{Timeout: gatewayQuestionWait + 20*time.Second}
	post := func(path string, body string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, "http://"+options.gateway+path, bytes.NewReader([]byte(body)))
		if err != nil {
			return 0, err.Error()
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+issued.Key)
		resp, err := client.Do(req)
		if err != nil {
			return 0, fmt.Sprintf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	return options, self, post
}

// pendingQuestionOn is the id of the pending first-use question of program
// on action and resource, or "".
func pendingQuestionOn(t *testing.T, options runtimeFlags, program, action, resource string) string {
	t.Helper()
	for _, q := range pendingFirstUse(t, options) {
		p, a, r, ok := asks.FirstUse(q.Key, q.About, q.Text)
		if ok && oasetup.SamePrograms(p, program) && a == action && r == resource {
			return q.ID
		}
	}
	return ""
}

// INF-S7, research/wake-and-inference-rights/REPORT.md recommendation 7: a
// synchronous image@1 or speech@1 call refused for want of its output
// profile admits the paired first-use question on output:image or
// output:speech, as a job refused for its output does. The window holds the
// call on that question (INF-W10); one Allow writes content.write and
// content.read on that profile, and the held call is admitted again and
// completes.
func TestASynchronousOutputRefusalAdmitsThePairedQuestion(t *testing.T) {
	options, self, post := syncOutputApp(t, true)
	for _, c := range syncOutputCalls {
		t.Run(c.name, func(t *testing.T) {
			type reply struct {
				code int
				body string
			}
			held := make(chan reply, 1)
			go func() {
				code, body := post(c.path, c.body)
				held <- reply{code, body}
			}()
			var question string
			eventuallyInTest(t, "the paired question on "+c.resource, func() bool {
				question = pendingQuestionOn(t, options, self, contentWriteAction, c.resource)
				return question != ""
			})
			select {
			case r := <-held:
				t.Fatalf("the call without %s answered before the person did: %d %s", c.resource, r.code, r.body)
			default:
			}
			allowed := answerFirstUse(t, options, question, "allow")
			if allowed.Edit == nil || allowed.Edit.Outcome.String() != "applied" || allowed.PairedEdit == nil || allowed.PairedEdit.Outcome.String() != "applied" ||
				allowed.Paired == nil || allowed.Paired.Action != contentReadAction || allowed.Paired.Resource != c.resource {
				t.Fatalf("one Allow on %s %+v", c.resource, allowed)
			}
			if r := <-held; r.code != http.StatusOK {
				t.Fatalf("the held call after Allow on %s: %d %s", c.resource, r.code, r.body)
			}
		})
	}
}

// INF-V4 for a hosted server (INF-A3): the call asks one question about
// the account in place of complete on the host. In this in-process fixture
// the test executable is both the app and the runtime, which holds apply on
// the account for its own host checks, so the account question cannot be
// reached here. runtime_hosted_use_test.go covers it
// (TestHostedServerFirstUseAsksOnceAboutItsAccount).
