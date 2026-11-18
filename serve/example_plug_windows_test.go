//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

var plugChatFixture compiledFixtureImage

// buildPlugChatImage compiles package plug's tests: TestPlugChatFixture is
// a plug's chat process built from the library.
func buildPlugChatImage(path string) error {
	module, err := filepath.Abs(filepath.Join("..", "mcp-gateway", "gateway", "plug"))
	if err != nil {
		return err
	}
	out, err := exec.Command("go", "-C", module, "test", "-c", "-o", path, ".").CombinedOutput()
	if err != nil {
		return fmt.Errorf("plug fixture build: %w\n%s", err, out)
	}
	return nil
}

// examplePlugReceives runs a plug built from package plug as the example
// integration's chat process against the runtime: its chat's mailbox opens
// through the registry, and a note from a Codex chat reaches it.
func examplePlugReceives(t *testing.T) {
	folder := t.TempDir()
	run, _ := messages1608Fixture(t)
	const codexApp = "oa-codex-integration"
	images := map[string]string{exampleIntegrationApp: filepath.Join(folder, exampleIntegrationApp+".exe"), codexApp: filepath.Join(folder, codexApp+".exe")}
	plugChatFixture.write(t, images[exampleIntegrationApp], buildPlugChatImage)
	writeMessagesGatewayFixture(t, images[codexApp])
	programs := map[string]string{}
	for name, image := range images {
		descriptor := wire.ApplicationDescriptor{Name: name, Title: name, Program: identity.NormalizeSubjectProgram(image)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(name, got)
		}
		agent1478Set(t, run, name, "", true)
		answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
		agent1478Wait(t, run, name, "enrolled")
		programs[name] = descriptor.Program
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[codexApp]}, ActionApplicationMessage, "app:"+exampleIntegrationApp, true); err != nil {
		t.Fatal(err)
	}
	appEndpoint := fullEndpoint(t, "plug-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "plug-runtime"), LogEndpoint: fullEndpoint(t, "plug-log"), ConfigEndpoint: fullEndpoint(t, "plug-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	host, err := facaderuntime.Listen(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		apps.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	gateways := map[string]*directionGateway{
		exampleIntegrationApp: {name: "plug", application: exampleIntegrationApp, chat: "example-chat-1", meta: mcp.Meta{"example/chat": "example-chat-1", "example/title": "Plan the trip"}},
		codexApp:              {name: "codex", application: codexApp, chat: "22222222-2222-4222-8222-000000000009", meta: mcp.Meta{"threadId": "22222222-2222-4222-8222-000000000009"}},
	}
	for name, g := range gateways {
		var cmd *exec.Cmd
		if name == exampleIntegrationApp {
			config, _ := json.Marshal(struct {
				Endpoint, State, Application string
				Server                       listen.ServerExpectation
			}{opts.Endpoint, t.TempDir(), name, runtimeExpectation(t)})
			cmd = exec.CommandContext(ctx, images[name], "-test.run=^TestPlugChatFixture$", "-test.count=1")
			cmd.Env = append(os.Environ(), "OA_PLUG_CHAT_FIXTURE="+string(config))
		} else {
			config, _ := json.Marshal(struct {
				Endpoint, State, Application, Context string
				Server                                listen.ServerExpectation
				ChatServer                            bool
			}{opts.Endpoint, t.TempDir(), name, "plug-sender", runtimeExpectation(t), true})
			cmd = exec.CommandContext(ctx, images[name], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
			cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "plug-host-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("connection", name, err, g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
	}
	gateways[exampleIntegrationApp].start(t, ctx, "oa_chat_start", map[string]any{})
	gateways[codexApp].start(t, ctx, "oa_codex_session_start", map[string]any{})
	for _, g := range gateways {
		for deadline := testWaitDeadline(t); g.context == ""; {
			run.d.mu.Lock()
			if run.d.nativeInboxes != nil {
				for _, row := range run.d.nativeInboxes.rows {
					if row.application == g.application && row.chatID == g.chat && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row) {
						g.context = row.context
					}
				}
			}
			run.d.mu.Unlock()
			if g.context == "" && time.Now().After(deadline) {
				t.Fatal("the chat's mailbox never opened", g.name, g.diagnostics.String())
			}
			if g.context == "" {
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	plug, codex := gateways[exampleIntegrationApp], gateways[codexApp]
	body := "A note for the plug's chat."
	sent := codex.call(t, ctx, "oa_messages_send", map[string]any{"receiver": exampleIntegrationApp, "context": plug.context, "kind": "note", "body": body, "idempotency_key": "plug-note-1"})
	if sent["outcome"] != "sent" {
		t.Fatal("send", sent)
	}
	got := plug.read(t, ctx)
	if len(got) != 1 || got[0].Body != body || got[0].Header.From != "app:"+codexApp {
		t.Fatal("received", got, plug.diagnostics.String())
	}
}
