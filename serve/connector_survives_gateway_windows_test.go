//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

// F53 (ruling 2026-11-28-connector-announce-refusal): a Codex helper on a
// live runtime that was never restarted parked for 5.4 hours after one
// presence call was refused. The actual Claude and Codex gateway processes
// serve one stdio MCP session against the real runtime, registry and
// Messages schema. One presence call from the gateway's process meets a
// failed caller-session lookup, or a session the runtime refuses once; the
// same MCP session answers oa_messages_wait and oa_models_list before and
// after it.
func TestConnectorSurvivesOneRefusedPresenceCall(t *testing.T) {
	raw := messagesGatewayImage(t)
	for _, application := range []string{"oa-claude-integration", "oa-codex-integration"} {
		for _, c := range []struct {
			name   string
			method string // the stack frame the failed lookup must be in
			state  applicationSessionState
			want   string // the runtime's answer to that call
		}{
			// Runtime side: an unread session answers unavailable.
			{"announce_session_unread", "applicationsReceiver).Announce", sessionUnreadCaller, "unavailable"},
			{"inbox_open_session_unread", "openNativeInboxClaimOnce", sessionUnreadCaller, "unavailable"},
			// Helper side: one forbidden Announce is confirmed by a fresh
			// attempt before the helper parks.
			{"announce_forbidden_once", "applicationsReceiver).Announce", sessionOther, "forbidden"},
			// A definite foreign session stays refused: the helper parks
			// after the confirming attempt and no instance is left behind.
			{"foreign_session_parks", "applicationsReceiver).Announce", sessionOther, "parked"},
		} {
			t.Run(application+"/"+c.name, func(t *testing.T) {
				helper := filepath.Join(t.TempDir(), application+".exe")
				if err := os.WriteFile(helper, raw, 0o700); err != nil {
					t.Fatal(err)
				}
				// The session's cleanup closes the helper first.
				t.Cleanup(func() { removeHelperImage(t, helper) })
				connectorSurvivesPresenceRefusal(t, application, helper, c.method, c.state, c.want)
			})
		}
	}
}

func connectorSurvivesPresenceRefusal(t *testing.T, application, helper, method string, state applicationSessionState, want string) {
	run, _ := messages1608Fixture(t)
	gateway := wire.ApplicationDescriptor{Name: application, Title: "Survivor", Program: identity.NormalizeSubjectProgram(helper)}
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

	// The seam: one lookup from the gateway's process, inside method, fails.
	var gatewayPID atomic.Int64
	var armed atomic.Bool
	fired := make(chan struct{})
	var once sync.Once
	prior := applicationSessionOf
	applicationSessionOf = func(peer *identity.Peer) (string, applicationSessionState) {
		session, got := prior(peer)
		if !armed.Load() || peer == nil {
			return session, got
		}
		process, err := peer.Process.AtLeast(identity.ProofPID)
		if err != nil || int64(process.PID) != gatewayPID.Load() {
			return session, got
		}
		stack := make([]byte, 64<<10)
		if !strings.Contains(string(stack[:runtime.Stack(stack, false)]), method) {
			return session, got
		}
		if want != "parked" && !armed.CompareAndSwap(true, false) {
			return session, got
		}
		once.Do(func() { close(fired) })
		return session, state
	}
	t.Cleanup(func() { applicationSessionOf = prior })

	var reportMu sync.Mutex
	var reports []string
	// Endpoint names are unique per process and subtest: parallel agents run
	// this test in other worktrees at the same time.
	prefix := fmt.Sprintf("survivor-%d-%08x-", os.Getpid(), crc32.ChecksumIEEE([]byte(t.Name())))
	appEndpoint := fullEndpoint(t, prefix+"applications")
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, prefix+"runtime"), LogEndpoint: fullEndpoint(t, prefix+"log"), ConfigEndpoint: fullEndpoint(t, prefix+"config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), ApplicationsEndpoint: appEndpoint}
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) {
		reportMu.Lock()
		reports = append(reports, err.Error())
		reportMu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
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
	served := make(chan error, 1)
	go func() { served <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		apps.Close()
		<-served
	})

	chat := "survivor-chat"
	config, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
		ManualPresenceRenewal                 bool
	}{opts.Endpoint, t.TempDir(), gateway.Name, chat, runtimeExpectation(t), true})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(run.ctx, helper, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
	cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
	diagnostics := new(bytes.Buffer)
	cmd.Stderr = diagnostics
	session, err := mcp.NewClient(&mcp.Implementation{Name: "survivor-host", Version: "fixture"}, nil).Connect(run.ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal("gateway connection", err, diagnostics.String())
	}
	t.Cleanup(func() { session.Close() })
	gatewayPID.Store(int64(cmd.Process.Pid))

	peer := messageActor{Account: policy.owner, Program: peerProgram, ObservedProgram: peerProgram, Application: "native-agent", Context: "survivor-peer"}
	sent := 0
	send := func() string {
		t.Helper()
		sent++
		request := msg.SendRequest{To: "app:" + gateway.Name, Context: chat, Kind: msg.KindNote, Body: fmt.Sprintf("note %d", sent), IdempotencyKey: fmt.Sprintf("survivor-note-%d", sent), ExpiresUnixMs: time.Now().Add(survivorNoteLifetime).UnixMilli()}
		out := apps.messages.accept(run.ctx, peer, gateway.Program, request, false, "")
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
	// wait reads until the gateway answers the note's page; every call
	// answers within its admission wait.
	wait := func(after, id string) string {
		t.Helper()
		args := map[string]any{"wait_ms": 0}
		if after != "" {
			args["after"] = after
		}
		var last page
		for deadline := testWaitDeadline(t); ; {
			call, cancelCall := context.WithDeadline(run.ctx, testWaitDeadline(t))
			out, err := session.CallTool(call, &mcp.CallToolParams{Name: "oa_messages_wait", Arguments: args})
			hung := call.Err() != nil
			cancelCall()
			if hung {
				t.Fatal("oa_messages_wait did not answer", err, diagnostics.String())
			}
			if err != nil {
				t.Fatal("oa_messages_wait transport", err, diagnostics.String())
			}
			if !out.IsError && out.StructuredContent != nil {
				encoded, _ := json.Marshal(out.StructuredContent)
				last = page{}
				if json.Unmarshal(encoded, &last) == nil && last.Outcome == "page" && len(last.Messages) == 1 && last.Messages[0].Header.MessageID == id {
					return last.Cursor
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("oa_messages_wait never read the note", last, diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// models answers oa_models_list on the same session. This runtime
	// serves no router, so the answer is a tool result naming that; what
	// matters is that the session answers, the same way before and after.
	models := func() string {
		t.Helper()
		call, cancelCall := context.WithDeadline(run.ctx, testWaitDeadline(t))
		defer cancelCall()
		out, err := session.CallTool(call, &mcp.CallToolParams{Name: "oa_models_list", Arguments: map[string]any{}})
		if err != nil || call.Err() != nil {
			t.Fatal("oa_models_list did not answer", err, diagnostics.String())
		}
		encoded, _ := json.Marshal(out.StructuredContent)
		var answer struct {
			Outcome string `json:"outcome"`
		}
		json.Unmarshal(encoded, &answer)
		return fmt.Sprint(out.IsError, answer.Outcome)
	}

	cursor := wait("", send())
	before := models()

	armed.Store(true)
	tick, cancelTick := testWaitContext(t, run.ctx)
	result, err := session.CallTool(tick, &mcp.CallToolParams{Name: "fixture_renew_presence", Arguments: map[string]any{}})
	cancelTick()
	if err != nil || result == nil || result.IsError {
		t.Fatal("queue the gateway's renewal", err, diagnostics.String())
	}
	select {
	case <-fired:
	case <-time.After(time.Until(testWaitDeadline(t))):
		t.Fatal("no presence call met the failed lookup", diagnostics.String())
	}
	if want == "unavailable" {
		deadline := testWaitDeadline(t)
		for {
			reportMu.Lock()
			logged := strings.Join(reports, "\n")
			reportMu.Unlock()
			if strings.Contains(logged, "answered unavailable: the caller's caller session could not be read") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no host log line names the unread fact", logged)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	if want == "parked" {
		// Every tool answers refused on the same session, and the runtime
		// holds no instance of the application.
		deadline := testWaitDeadline(t)
		for {
			call, cancelCall := context.WithDeadline(run.ctx, testWaitDeadline(t))
			out, err := session.CallTool(call, &mcp.CallToolParams{Name: "oa_messages_wait", Arguments: map[string]any{"wait_ms": 0}})
			cancelCall()
			if err != nil {
				t.Fatal("oa_messages_wait transport", err, diagnostics.String())
			}
			encoded, _ := json.Marshal(out.StructuredContent)
			if out.IsError && strings.Contains(string(encoded), `"refused"`) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("a foreign session never parked the helper", string(encoded), diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
		run.d.mu.Lock()
		for id, lease := range run.d.instances {
			if lease.application == gateway.Name && time.Now().Before(lease.deadline) {
				run.d.unlock()
				t.Fatal("a refused helper keeps a live instance", id)
			}
		}
		run.d.unlock()
		return
	}

	// The same stdio MCP session re-admits and reads on.
	cursor = wait(cursor, send())
	if after := models(); after != before {
		t.Fatal("oa_models_list answered differently after the refusal", before, after)
	}
	wait(cursor, send())
}

// survivorNoteLifetime is each note's lifetime: a message property, longer
// than any wait in the test, never a wait itself.
const survivorNoteLifetime = time.Hour
