package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/startprofile"
)

func TestAgentStartOwnedBootstrapSingleFixedCall(t *testing.T) {
	for _, mode := range []string{"single", "target", "payload_refused", "missing_metadata", "malformed_metadata", "malformed_target", "canonical_missing", "cold_malformed", "cold_model_payload"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			serverSide, clientSide := net.Pipe()
			var calls atomic.Int32
			var received atomic.Value
			done := make(chan error, 1)
			go func() {
				done <- serveReceiverStartOwned(ctx, serverSide, serverSide, func(_ context.Context, _ startprofile.CustodyBinding, target string) receiverStartAnswer {
					calls.Add(1)
					received.Store(target)
					answer := receiverStartAnswer{Result: applications.HostActivationResult{Outcome: applications.HostActivationOutcomeApplied}}
					if target != "" {
						answer.Delivery = agentDeliveryDesktopQueue
					}
					return answer
				})
			}()
			client, err := mcp.NewClient(&mcp.Implementation{Name: "owned-runtime-fixture", Version: "1"}, nil).Connect(ctx, &receiverStartTransport{&receiverStartConnection{reader: clientSide, writer: clientSide}}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{}
			if mode == "payload_refused" {
				args["prompt"] = "PEER_BODY_NOT_AUTHORITY"
			}
			if mode == "cold_model_payload" {
				args["oa_receiver_cold"] = map[string]any{"context": "chat-forged"}
			}
			binding := startprofile.CustodyBinding{Account: "fixture-account", ProgramKey: "fixture-key", EnrollmentRevision: "fixture-enrollment", RecipeDigest: strings.Repeat("a", 64)}
			meta := binding.Metadata()
			if mode == "missing_metadata" {
				meta = nil
			}
			if mode == "target" {
				meta[startprofile.TargetMetaKey] = "attach-0123456789abcdef01234567"
			}
			if mode == "canonical_missing" {
				meta[startprofile.TargetMetaKey] = "chat-forged"
			}
			if mode == "cold_malformed" {
				meta[startprofile.TargetMetaKey] = "chat-forged"
				meta[startprofile.ColdResumeMetaKey] = map[string]any{"context": "chat-forged"}
			}
			if mode == "malformed_target" {
				meta[startprofile.TargetMetaKey] = "../peer chosen"
			}
			if mode == "malformed_metadata" {
				meta = map[string]any{startprofile.CustodyMetaKey: map[string]any{"account": "spoofed"}}
			}
			result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "receiver_start", Arguments: args, Meta: meta})
			if mode != "single" && mode != "target" {
				if err == nil && !result.IsError {
					t.Fatal("nonempty private payload accepted")
				}
				if calls.Load() != 0 {
					t.Fatal(calls.Load())
				}
			} else {
				if err != nil || result.IsError || len(result.Content) != 1 {
					t.Fatal(result, err)
				}
				out, err := applications.DecodeHostActivationResult([]byte(result.Content[0].(*mcp.TextContent).Text))
				if err != nil || out.Outcome != applications.HostActivationOutcomeApplied {
					t.Fatal(out, err)
				}
				if again, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "receiver_start", Arguments: map[string]any{}}); err == nil && !again.IsError {
					t.Fatal("second dispatch accepted")
				}
				if calls.Load() != 1 {
					t.Fatal(calls.Load())
				}
				if want := map[string]string{"single": "", "target": "attach-0123456789abcdef01234567"}[mode]; received.Load() != want {
					t.Fatal("target not passed exactly", received.Load())
				}
				// The runtime learns how an addressed session received the
				// turn on the same private channel; OA's own conversation
				// reports nothing.
				if want := map[string]any{"single": nil, "target": agentDeliveryDesktopQueue}[mode]; result.Meta[agentDeliveryMetaKey] != want {
					t.Fatal("delivery not reported", result.Meta)
				}
			}
			client.Close()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

type receiverSessionsCloseGate struct {
	net.Conn
	allowClose <-chan struct{}
}

func (c receiverSessionsCloseGate) Close() error {
	<-c.allowClose
	return c.Conn.Close()
}

func TestAgentStartOwnedSessionsCallerDeadline(t *testing.T) {
	for _, source := range []string{"launcher", "request"} {
		t.Run(source, func(t *testing.T) {
			caller := testCaller(t)
			launcher, cancelLauncher := context.WithCancel(caller)
			defer cancelLauncher()
			request, cancelRequest := context.WithCancel(caller)
			defer cancelRequest()
			serverSide, clientSide := net.Pipe()
			allowClose := make(chan struct{})
			// Keep carrier closure from cancelling the request in the launcher case.
			server := receiverSessionsCloseGate{Conn: serverSide, allowClose: allowClose}
			serverDone := make(chan struct{})
			defer func() {
				close(allowClose)
				clientSide.Close()
				serverSide.Close()
				select {
				case <-serverDone:
				case <-caller.Done():
					t.Error("receiver server did not exit", caller.Err())
				}
			}()
			binding := startprofile.CustodyBinding{Account: "fixture-account", ProgramKey: "fixture-key", EnrollmentRevision: "fixture-enrollment", RecipeDigest: strings.Repeat("a", 64)}
			entered := make(chan context.Context, 1)
			go func() {
				defer close(serverDone)
				_ = serveReceiverStartOwned(launcher, server, server, nil, func(call context.Context, got startprofile.CustodyBinding) ([]receiverSession, error) {
					if got != binding {
						return nil, errors.New("receiver sessions: fixture custody mismatch")
					}
					entered <- call
					select {
					case <-call.Done():
						return nil, call.Err()
					case <-caller.Done():
						return nil, caller.Err()
					}
				})
			}()
			client, err := mcp.NewClient(&mcp.Implementation{Name: "owned-runtime-fixture", Version: "1"}, nil).Connect(caller, &receiverStartTransport{&receiverStartConnection{reader: clientSide, writer: clientSide}}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { client.Close() })
			result := make(chan error, 1)
			go func() {
				_, err := client.CallTool(request, &mcp.CallToolParams{Name: "receiver_sessions", Arguments: map[string]any{}, Meta: binding.Metadata()})
				result <- err
			}()
			var call context.Context
			select {
			case call = <-entered:
			case err := <-result:
				t.Fatal("listing returned before entering its owner", err)
			case <-caller.Done():
				t.Fatal("listing did not enter its owner", caller.Err())
			}
			want, _ := launcher.Deadline()
			if deadline, ok := call.Deadline(); !ok || !deadline.Equal(want) {
				t.Fatalf("listing deadline = %v (%t), want %v", deadline, ok, want)
			}
			if source == "launcher" {
				cancelLauncher()
			} else {
				cancelRequest()
			}
			select {
			case <-call.Done():
				if !errors.Is(call.Err(), context.Canceled) {
					t.Fatal("listing ended without cancellation", call.Err())
				}
			case <-caller.Done():
				t.Fatal("listing did not observe cancellation", caller.Err())
			}
		})
	}
}

func TestAgentStartOwnedConfirmationPrecedesCarrierAndVendor(t *testing.T) {
	folder := t.TempDir()
	p := startprofile.Profile{Name: "claude-v1", Context: "fixed", Folder: folder, StateDir: filepath.Join(folder, "state"), CLIFileID: "registered-file-id", Model: "registered-model", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 100}
	confirmed := 0
	if code := ownedReceiverStartCommand(p.Arguments(), nil, nil, func(context.Context, startprofile.Profile) error { confirmed++; return errors.New("unknown_method") }); code != 3 || confirmed != 1 {
		t.Fatal(code, confirmed)
	}
}
