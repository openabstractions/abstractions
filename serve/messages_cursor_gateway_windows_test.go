//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// MSG-WAIT-CURSOR-GAP and F53, architect ruling 2026-11-28, 3, 4 and 8, end
// to end in the Claude and the Codex gateway paths: the actual gateway
// process reads its chat through the runtime with oa_messages_wait, passing
// each page's cursor as after. Across a helper re-admission (a new gateway
// process for the same chat), a runtime restart under the live helper and an
// entry that expires before acknowledgement, every page answers ok with only
// the new message.
func TestMessagesCursorChainsAcrossReadmissionAndRuntimeRestart(t *testing.T) {
	raw := messagesGatewayImage(t)
	for _, application := range []string{"oa-claude-integration", "oa-codex-integration"} {
		t.Run(application, func(t *testing.T) {
			helper := filepath.Join(t.TempDir(), application+".exe")
			if err := os.WriteFile(helper, raw, 0o700); err != nil {
				t.Fatal(err)
			}
			messagesCursorGatewayPath(t, application, helper)
		})
	}
}

// cursorRuntime is one runtime process lifetime: its host and message store.
type cursorRuntime struct {
	apps   *applicationsHost
	cancel context.CancelFunc
	host   *facaderuntime.Host
	done   chan error
}

func messagesCursorGatewayPath(t *testing.T, application, helper string) {
	run, _ := messages1608Fixture(t)
	gateway := wire.ApplicationDescriptor{Name: application, Title: "Cursor reader", Program: identity.NormalizeSubjectProgram(helper)}
	if got := run.d.register(run.ctx, run.f.panel, gateway); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	agent1478Set(t, run, gateway.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, gateway.Name).ID, "keep")
	agent1478Wait(t, run, gateway.Name, "enrolled")
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	peerProgram := identity.NormalizeSubjectProgram(exe)
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: peerProgram}, ActionApplicationMessage, "app:"+gateway.Name, true); err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	clock := time.Now()
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	appEndpoint := fullEndpoint(t, "cursor-applications")
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "cursor-runtime"), LogEndpoint: fullEndpoint(t, "cursor-log"), ConfigEndpoint: fullEndpoint(t, "cursor-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), ApplicationsEndpoint: appEndpoint}
	start := func() *cursorRuntime {
		t.Helper()
		apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
		if err != nil {
			t.Fatal(err)
		}
		if apps.messages, err = openMessageStore(run.state, now); err != nil {
			t.Fatal(err)
		}
		apps.messageRights = policy
		o := opts
		o.Applications = apps
		host, err := facaderuntime.Listen(o)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := runtimeTestContext(t, run.ctx)
		rt := &cursorRuntime{apps: apps, cancel: cancel, host: host, done: make(chan error, 1)}
		go func() { rt.done <- host.Serve(ctx) }()
		return rt
	}
	stop := func(rt *cursorRuntime) {
		t.Helper()
		rt.cancel()
		rt.host.Close()
		rt.apps.Close()
		if err := <-rt.done; err != nil {
			t.Error(err)
		}
		// A restarted runtime process starts with no native inboxes; this
		// fixture's directory outlives the host it served.
		run.d.mu.Lock()
		run.d.nativeInboxesClosed, run.d.nativeInboxes = false, nil
		run.d.unlock()
	}
	rt := start()
	t.Cleanup(func() {
		if rt != nil {
			stop(rt)
		}
	})

	chat := "cursor-chat"
	state := t.TempDir()
	config, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
	}{opts.Endpoint, state, gateway.Name, chat, runtimeExpectation(t)})
	if err != nil {
		t.Fatal(err)
	}
	var process *os.Process
	connect := func() (*mcp.ClientSession, *bytes.Buffer) {
		t.Helper()
		cmd := exec.CommandContext(run.ctx, helper, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		diagnostics := new(bytes.Buffer)
		cmd.Stderr = diagnostics
		session, err := mcp.NewClient(&mcp.Implementation{Name: "cursor-host", Version: "fixture"}, nil).Connect(run.ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("gateway connection", err, diagnostics.String())
		}
		process = cmd.Process
		return session, diagnostics
	}
	session, diagnostics := connect()
	t.Cleanup(func() { session.Close() })

	peer := messageActor{Account: policy.owner, Program: peerProgram, ObservedProgram: peerProgram, Application: "native-agent", Context: "cursor-peer"}
	sent := 0
	send := func(lifetime time.Duration) string {
		t.Helper()
		sent++
		request := msg.SendRequest{To: "app:" + gateway.Name, Context: chat, Kind: msg.KindNote, Body: fmt.Sprintf("note %d", sent), IdempotencyKey: fmt.Sprintf("cursor-note-%d", sent), ExpiresUnixMs: now().Add(lifetime).UnixMilli()}
		out := rt.apps.messages.accept(run.ctx, peer, gateway.Program, request, false, "")
		if out.Outcome != msg.OutcomeSent {
			t.Fatal(out)
		}
		return out.MessageID
	}
	type page struct {
		Outcome  string `json:"outcome"`
		Cursor   string `json:"cursor"`
		Messages []struct {
			Header struct {
				MessageID string `json:"message_id"`
			} `json:"header"`
		} `json:"messages"`
	}
	// wait reads until the gateway answers a page: it admits tools once its
	// inbox has opened, and after a runtime restart once it re-admitted.
	wait := func(after string, want ...string) string {
		t.Helper()
		args := map[string]any{"wait_ms": 0}
		if after != "" {
			args["after"] = after
		}
		var last page
		for deadline := testWaitDeadline(t); ; {
			// A tool call answers within its admission wait, also while the
			// helper re-admits.
			call, cancelCall := context.WithTimeout(run.ctx, time.Minute)
			out, err := session.CallTool(call, &mcp.CallToolParams{Name: "oa_messages_wait", Arguments: args})
			hung := call.Err() != nil
			cancelCall()
			if hung {
				t.Fatal("oa_messages_wait did not answer", after, err, diagnostics.String())
			}
			if err == nil && !out.IsError && out.StructuredContent != nil {
				encoded, _ := json.Marshal(out.StructuredContent)
				last = page{}
				if json.Unmarshal(encoded, &last) == nil && last.Outcome != "unavailable" && last.Outcome != "unknown" && last.Outcome != "forbidden" {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("oa_messages_wait", after, last, err, diagnostics.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
		if last.Outcome != "page" || len(last.Messages) != len(want) {
			t.Fatal("page", after, want, last)
		}
		for i, id := range want {
			if last.Messages[i].Header.MessageID != id {
				t.Fatal("page", after, want, last)
			}
		}
		return last.Cursor
	}

	cursor := wait("", send(time.Hour))
	cursor = wait(cursor, send(time.Hour))

	// Helper re-admission: a new gateway process for the same chat reads on
	// with the cursor the chat already holds.
	session.Close()
	session, diagnostics = connect()
	wait(cursor) // admitted; the previous page stays acknowledged
	cursor = wait(cursor, send(time.Hour))

	// Helper killed: the process ends without closing stdio, as a crash or
	// a stop by PID does. The agent host starts a new gateway for the same
	// chat, which reads on with the chat's cursor; the killed process's
	// inbox ends with its process.
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	session.Close()
	session, diagnostics = connect()
	cursor = wait(cursor, send(time.Hour))

	// Runtime restart under the live helper (F53): it reconnects and its
	// next Wait answers ok with the prior cursor.
	stop(rt)
	rt = start()
	cursor = wait(cursor, send(time.Hour))

	// An entry that expires before its page is acknowledged leaves the
	// cursor ok (ruling 2026-11-28, 4).
	cursor = wait(cursor, send(time.Minute))
	clockMu.Lock()
	clock = clock.Add(2 * time.Minute)
	clockMu.Unlock()
	cursor = wait(cursor, send(time.Hour))
	wait(cursor)
}
