package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go-core/resolverhost"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type unreadCredentialInput struct{ called bool }

func (u *unreadCredentialInput) Read([]byte) (int, error) {
	u.called = true
	return 0, io.EOF
}

func TestCredentialSecretCommandsRequireServerProof(t *testing.T) {
	endpoint, frames, _ := credentialCommandFixture(t, "current")
	for _, command := range []string{"add", "rotate"} {
		for _, source := range []string{"flag", "environment", "wrong program"} {
			t.Run(command+"/"+source, func(t *testing.T) {
				input := &unreadCredentialInput{}
				var diagnostics bytes.Buffer
				args := credentialWriteArgs(command)
				wantCode, wantText := oasetup.ExitUsage, "a named endpoint requires --runtime-program"
				switch source {
				case "flag":
					args = append(args, "--endpoint", endpoint)
				case "environment":
					t.Setenv(runtimeEndpointVar, endpoint)
				case "wrong program":
					args = append(args, "--endpoint", endpoint, "--runtime-program", filepath.Join(t.TempDir(), "other-runtime"))
					wantCode, wantText = oasetup.ExitNotResolved, oasetup.WrongRuntimeFirstLine
				}
				err := credentialsCommand(args, input, io.Discard, &diagnostics)
				assertExit(t, err, wantCode, source)
				if input.called || frames.Load() != 0 || !strings.Contains(diagnostics.String()+err.Error(), wantText) {
					t.Fatalf("credential refusal lost or reached input/receiver: %v, frames %d, input %v", err, frames.Load(), input.called)
				}
			})
		}
	}
}

func TestCredentialSecretCommandsUseVerifiedManagerAndLegacyHolder(t *testing.T) {
	for _, mode := range []string{"current", "legacy", "not ready"} {
		t.Run(mode, func(t *testing.T) {
			endpoint, _, writes := credentialCommandFixture(t, mode)
			for _, command := range []string{"add", "rotate"} {
				args := append(credentialWriteArgs(command), "--endpoint", endpoint)
				if mode == "not ready" {
					program := testProgram(t)
					var err error
					input := &unreadCredentialInput{}
					err = credentialsCommand(append(args, "--runtime-program", program), input, io.Discard, io.Discard)
					assertExit(t, err, oasetup.ExitNotResolved, command)
					if input.called || !strings.Contains(err.Error(), "not_ready") {
						t.Fatalf("unready manager reached secret input or lost its refusal: %v", err)
					}
					continue
				}
				if _, _, err := runCredentialsWithRuntimeProof(t, "fixture-value\n", args...); err != nil {
					t.Fatalf("verified %s: %v", command, err)
				}
			}
			var observed []string
			for len(writes) != 0 {
				observed = append(observed, <-writes)
			}
			if mode == "not ready" {
				if len(observed) != 0 {
					t.Fatal("an unready manager reached a write")
				}
			} else if !slices.Equal(observed, []string{mode + ":add", mode + ":rotate"}) {
				t.Fatalf("verified owner saw %v", observed)
			}
		})
	}
}

func TestCredentialSecretCommandsKeepOneInstalledSelection(t *testing.T) {
	t.Setenv(runtimeEndpointVar, "")
	for _, command := range []string{"add", "rotate"} {
		for _, mode := range []string{"current", "legacy"} {
			t.Run(command+"/"+mode, func(t *testing.T) {
				endpoint, _, writes := credentialCommandFixture(t, mode)
				other, otherFrames, _ := credentialCommandFixture(t, mode)
				selects := 0
				installation := credentialInstallation{selectRuntime: func(context.Context) (bootstrap.Selection, error) {
					selects++
					if selects == 1 {
						return bootstrap.Selection{Endpoint: endpoint, Server: runtimeExpectation(t)}, nil
					}
					return bootstrap.Selection{Endpoint: other, Server: runtimeExpectation(t)}, nil
				}}
				args := credentialWriteArgs(command)
				if command == "add" {
					args = append(args, "--use-by", runtimeExpectation(t).Program)
				}
				err := credentialsCommandWithInstallation(args, strings.NewReader("fixture-value\n"), io.Discard, io.Discard, installation)
				if command == "add" {
					// Reaching the separate Rights resolution proves Store succeeded.
					assertExit(t, err, oasetup.ExitNotResolved, command)
					var refused *client.ResolutionError
					if !errors.As(err, &refused) || refused.Contract != client.RightsOperatorContract {
						t.Fatalf("expected Rights resolution after Store: %v", err)
					}
					if status, ok := refused.Refusal(); !ok || status != client.ResolutionStatusUnavailable {
						t.Fatalf("expected unavailable Rights operator: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if selects != 1 || otherFrames.Load() != 0 || len(writes) != 1 || <-writes != mode+":"+command {
					t.Fatalf("credential command lost installed selection: selects=%d other frames=%d", selects, otherFrames.Load())
				}
			})
		}
	}
}

func TestCredentialSecretCommandActivatesOnlyTheBoundAbsentInstallation(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("explicit client activation uses the Windows or Linux bootstrap owner")
	}
	t.Setenv(runtimeEndpointVar, "")
	selected := bootstrap.Selection{Endpoint: shortMediationEndpoint(t), Server: runtimeExpectation(t)}
	var writes <-chan string
	selects, activations := 0, 0
	installation := credentialInstallation{
		selectRuntime: func(context.Context) (bootstrap.Selection, error) {
			selects++
			return selected, nil
		},
		activate: func(ctx context.Context, supplied bootstrap.Selection) error {
			activations++
			if ctx.Err() != nil || supplied != selected || activations != 1 {
				t.Fatal("activation lost its one live, exact installed selection")
			}
			_, writes = listenCredentialCommandFixture(t, "legacy", supplied.Endpoint)
			return nil
		},
	}
	err := credentialsCommandWithInstallation(credentialWriteArgs("add"), strings.NewReader("fixture-value\n"), io.Discard, io.Discard, installation)
	if err != nil || selects != 1 || activations != 1 || len(writes) != 1 || <-writes != "legacy:add" {
		t.Fatalf("installed activation did not retain the legacy route: selects=%d activations=%d err=%v", selects, activations, err)
	}
}

func TestCredentialSecretCommandsDoNotReadAfterActivationExpires(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("explicit client activation uses the Windows or Linux bootstrap owner")
	}
	t.Setenv(runtimeEndpointVar, "")
	// The process's signal watcher starts with its first Notify and stays
	// blocked in a system call. Started here, outside the bubble, it leaves
	// the bubble's clock free to reach the activation deadline.
	watch := make(chan os.Signal, 1)
	signal.Notify(watch, os.Interrupt)
	signal.Stop(watch)
	cases := []struct {
		name, command string
		timeout, want time.Duration
	}{
		{name: "default", command: "add", want: callBudget},
		{name: "shorter", command: "rotate", timeout: callBudget / 2, want: callBudget / 2},
		{name: "longer", command: "rotate", timeout: 2 * callBudget, want: callBudget},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			selected := bootstrap.Selection{Endpoint: shortMediationEndpoint(t), Server: runtimeExpectation(t)}
			synctest.Test(t, func(t *testing.T) {
				args := credentialWriteArgs(c.command)
				if c.timeout != 0 {
					args = append(args, "--timeout", c.timeout.String())
				}
				wantDeadline := time.Now().Add(c.want)
				input := &unreadCredentialInput{}
				selects, activations := 0, 0
				installation := credentialInstallation{
					selectRuntime: func(context.Context) (bootstrap.Selection, error) {
						selects++
						return selected, nil
					},
					activate: func(ctx context.Context, supplied bootstrap.Selection) error {
						activations++
						if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(wantDeadline) || ctx.Err() != nil || supplied != selected {
							t.Error("activation did not receive the live caller budget and exact selection")
							return errors.New("fixture activation precondition failed")
						}
						<-ctx.Done()
						// Simulate activation reporting belated success at the cutoff.
						return nil
					},
				}
				err := credentialsCommandWithInstallation(args, input, io.Discard, io.Discard, installation)
				assertExit(t, err, oasetup.ExitNotResolved, c.command)
				if !errors.Is(err, context.DeadlineExceeded) || input.called || selects != 1 || activations != 1 {
					t.Fatalf("expired activation: err=%v input=%t selects=%d activations=%d", err, input.called, selects, activations)
				}
			})
		})
	}
}

func credentialWriteArgs(command string) []string {
	args := []string{command, "fixture", "--from-stdin"}
	if command == "add" {
		args = append(args, "--target", "example.invalid", "--for", "inference")
	}
	return args
}

func credentialCommandFixture(t *testing.T, mode string) (string, *atomic.Int64, <-chan string) {
	t.Helper()
	endpoint := shortMediationEndpoint(t)
	frames, writes := listenCredentialCommandFixture(t, mode, endpoint)
	return endpoint, frames, writes
}

func listenCredentialCommandFixture(t *testing.T, mode, endpoint string) (*atomic.Int64, <-chan string) {
	t.Helper()
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("native program proof unavailable: %v", err)
	}
	reference := func(contract string, ready bool) resolverhost.Candidate {
		return resolverhost.Candidate{Reference: fwire.ServiceReference{Provider: "fixture", Capability: "abstraction.credentials", Contract: contract,
			Scope: fwire.ScopeLocal, Transport: resolution.LocalTransport, Endpoint: endpoint}, Ready: ready}
	}
	candidates := []resolverhost.Candidate{reference(client.CredentialsHolderContract, true)}
	writes := make(chan string, 8)
	var services []fwire.ServedService
	services = append(services, &cwire.HolderDispatcher{Handler: fixtureCredentialHolder{writes: writes}})
	if mode != "legacy" {
		candidates = append(candidates, reference(managerContract, mode == "current"))
		services = append(services, &cwire.ManagerDispatcher{Handler: fixtureCredentialManager{writes: writes}})
	}
	catalogue, err := resolverhost.New(candidates)
	if err != nil {
		t.Fatal(err)
	}
	services = append(services, &fwire.ResolverDispatcher{Handler: catalogue.ForCaller(func(fwire.ServiceReference) bool { return true })})
	listener, err := listen.Listen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	frames := &atomic.Int64{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
				if err != nil {
					return
				}
				defer call.Close()
				defer clear(call.Frame)
				frames.Add(1)
				reply, err := fwire.ServeEndpointContext(ctx, call.Frame, "fixture", "fixture", services...)
				if err == nil {
					err = call.Reply(reply)
				}
				if err != nil && ctx.Err() == nil {
					t.Error("fixture command response failed")
				}
			}()
		}
	}()
	t.Cleanup(func() {
		cancel()
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		<-done
	})
	return frames, writes
}

type fixtureCredentialHolder struct {
	cwire.Holder
	writes chan<- string
}

func (h fixtureCredentialHolder) Store(revision string, reg cwire.Registration) (cwire.StoreResult, error) {
	h.writes <- fixtureCredentialWrite("legacy:add", revision, "", reg.Name, reg.Secret)
	current := fixtureCredentialMetadata(reg, "stored")
	return cwire.StoreResult{Outcome: cwire.StoreOutcomeStored, Revision: current.Revision, Current: &current}, nil
}

func (h fixtureCredentialHolder) Rotate(revision string, rotation cwire.Rotation) (cwire.RotateResult, error) {
	h.writes <- fixtureCredentialWrite("legacy:rotate", revision, "stored", rotation.Name, rotation.Secret)
	current := fixtureCredentialMetadata(fixtureExistingCredential(rotation.Name, rotation.Expires), "rotated")
	return cwire.RotateResult{Outcome: cwire.RotateOutcomeRotated, Revision: current.Revision, Current: &current}, nil
}

func (fixtureCredentialHolder) List(string, int64) (cwire.MetadataPage, error) {
	return cwire.MetadataPage{Outcome: cwire.PageOutcomePage, Complete: true, Limits: cwire.Limits{SecureStore: cwire.SecureStoreFile0600},
		Records: []cwire.Metadata{fixtureCredentialMetadata(fixtureExistingCredential("fixture", ""), "stored")}}, nil
}

type fixtureCredentialManager struct {
	cwire.Manager
	writes chan<- string
}

func (m fixtureCredentialManager) Store(revision string, reg cwire.Registration, _ int64) (cwire.StoreResultV2, error) {
	m.writes <- fixtureCredentialWrite("current:add", revision, "", reg.Name, reg.Secret)
	current := fixtureCredentialMetadataV2(fixtureCredentialMetadata(reg, "stored"))
	return cwire.StoreResultV2{Outcome: cwire.StoreOutcomeV2Stored, Revision: current.Revision, Current: current}, nil
}

func (m fixtureCredentialManager) Rotate(revision string, rotation cwire.Rotation, _ int64) (cwire.RotateResultV2, error) {
	m.writes <- fixtureCredentialWrite("current:rotate", revision, "stored", rotation.Name, rotation.Secret)
	current := fixtureCredentialMetadataV2(fixtureCredentialMetadata(fixtureExistingCredential(rotation.Name, rotation.Expires), "rotated"))
	return cwire.RotateResultV2{Outcome: cwire.RotateOutcomeV2Rotated, Revision: current.Revision, Current: current}, nil
}

func fixtureExistingCredential(name, expires string) cwire.Registration {
	return cwire.Registration{Name: name, Kind: "bearer", Expires: expires,
		Scope: cwire.Scope{Targets: []string{"example.invalid"}, Consumers: expandConsumers([]string{"inference"})}}
}

func fixtureCredentialMetadata(reg cwire.Registration, revision string) cwire.Metadata {
	return cwire.Metadata{Name: reg.Name, Kind: reg.Kind, Revision: revision, State: cwire.StateActive,
		Scope: reg.Scope, RegisteredBy: cwire.Subject{Account: "fixture-account", Program: "fixture-program"},
		Registered: cwire.FormatTimestamp(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)),
		Expires:    reg.Expires, Header: reg.Header}
}

func fixtureCredentialMetadataV2(m cwire.Metadata) *cwire.MetadataV2 {
	return &cwire.MetadataV2{Name: m.Name, Kind: m.Kind, Revision: m.Revision, State: m.State,
		Scope: m.Scope, RegisteredBy: rightswire.Subject{Account: m.RegisteredBy.Account, Program: m.RegisteredBy.Program},
		Registered: m.Registered, Expires: m.Expires, Header: m.Header}
}

func fixtureCredentialWrite(operation, revision, expectedRevision, name string, value []byte) string {
	if revision != expectedRevision || name != "fixture" || !bytes.Equal(value, []byte("fixture-value")) {
		return "unexpected " + operation
	}
	return operation
}
