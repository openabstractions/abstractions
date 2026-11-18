package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"net"
	"net/http"
	"os/user"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	websocket "github.com/openabstractions/abstraction-inference/adapters/go/transportws"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// startInferenceRuntime runs an isolated runtime with a file credentials
// backend (file-0600 on Linux, the DPAPI file store on Windows) until the
// returned stop is called or the test ends.
func startInferenceRuntime(t *testing.T, options runtimeFlags) func() {
	t.Helper()
	skipWithoutScreenSession(t)
	writeStateFile(t, filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n")
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		dumpGoroutines()
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// listening reports whether something accepts TCP connections at address.
func listening(address string) bool {
	c, err := net.DialTimeout("tcp4", address, 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// The persisted gateway setting: off by default, gateway on opens the window
// on the running runtime and keeps it open across a restart without
// --gateway, gateway off closes the listener, a caller without host.manage is
// refused, and an address off loopback is invalid.
func TestGatewaySettingOpensAndClosesTheWindowAcrossRestarts(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("this platform cannot bind a loopback peer")
	}
	options, _ := isolatedRuntime(t)
	address := freeLoopbackPort(t)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	stop := startInferenceRuntime(t, options)

	out, err := runInference(t, append([]string{"gateway", "status"}, endpoint...)...)
	if err != nil || !strings.Contains(out, "setting: off") || !strings.Contains(out, "window:  closed") {
		t.Fatalf("default status: %v\n%s", err, out)
	}
	if listening(address) {
		t.Fatalf("something listens on %s before gateway on", address)
	}
	out, err = runInference(t, append([]string{"gateway", "on", "--address", address}, endpoint...)...)
	if err != nil || !strings.Contains(out, "setting: on at "+address) || !strings.Contains(out, "listening on http://"+address+"/v1") {
		t.Fatalf("gateway on: %v\n%s", err, out)
	}
	if !listening(address) {
		t.Fatal("gateway on did not open the listener")
	}

	stop()
	if listening(address) {
		t.Fatal("the window outlived its runtime")
	}
	stop = startInferenceRuntime(t, options)
	if !listening(address) {
		t.Fatal("the setting did not reopen the window after a restart")
	}
	out, err = runInference(t, append([]string{"gateway", "status", "--json"}, endpoint...)...)
	if err != nil || !strings.Contains(out, `"Open":true`) || !strings.Contains(out, `"Listening":true`) {
		t.Fatalf("status after restart: %v\n%s", err, out)
	}

	call, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	operator, err := fixtureMachine(t, options.endpoint).ResolveInferenceOperator(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := operator.WithContext(call).Gateway()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0.0.0.0:8793", "192.168.0.2:8793", "localhost:8793", "[::1]:8793", "127.0.0.1:0"} {
		change, err := operator.WithContext(call).SetGateway(state.Revision, true, bad)
		if err != nil || change.Outcome.String() != "invalid" || change.Reason != "address" {
			t.Fatalf("SetGateway %s: %+v %v", bad, change, err)
		}
	}
	if _, err := runInference(t, append([]string{"gateway", "on", "--address", "0.0.0.0:8793"}, endpoint...)...); err == nil {
		t.Fatal("the command line accepted an address off loopback")
	}

	out, err = runInference(t, append([]string{"gateway", "off"}, endpoint...)...)
	if err != nil || !strings.Contains(out, "setting: off") || !strings.Contains(out, "window:  closed") {
		t.Fatalf("gateway off: %v\n%s", err, out)
	}
	if listening(address) {
		t.Fatal("gateway off left the listener open")
	}
	stop()
	startInferenceRuntime(t, options)
	if listening(address) {
		t.Fatal("gateway off did not survive a restart")
	}

	// A caller without host.manage: deny the rule this operator program holds by
	// installation, then every gateway call is forbidden.
	self := testProgram(t)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	rightsOperator, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := rightsOperator.ListPolicyContext(call, "", 1)
	if err != nil || page.Outcome.String() != "page" {
		t.Fatalf("list policy: %+v %v", page, err)
	}
	deny := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: filepath.Clean(self)}, Action: inference.ActionHostManage, Resource: "account", Permit: false}
	if edit, err := rightsOperator.SetRuleContext(call, page.Revision, deny); err != nil || edit.Outcome.String() != "applied" {
		t.Fatalf("deny host.manage: %+v %v", edit, err)
	}
	operator, err = fixtureMachine(t, options.endpoint).ResolveInferenceOperator(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := operator.WithContext(call).Gateway(); err != nil || state.Outcome.String() != "forbidden" || state.Revision != "" {
		t.Fatalf("Gateway without host.manage: %+v %v", state, err)
	}
	if change, err := operator.WithContext(call).SetGateway("", true, address); err != nil || change.Outcome.String() != "forbidden" {
		t.Fatalf("SetGateway without host.manage: %+v %v", change, err)
	}
	_, err = runInference(t, append([]string{"gateway", "on", "--address", address}, endpoint...)...)
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitRefusedCall || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("gateway on without host.manage: %v", err)
	}
	if listening(address) {
		t.Fatal("a refused gateway on opened the listener")
	}
}

type gatewayRetirementFixtureChat struct{ *inference.Provider }

func (gatewayRetirementFixtureChat) PreflightLive(context.Context, inference.Subject, iwire.LiveRequest) iwire.Admission {
	return iwire.Admission{Outcome: iwire.StartOutcomeAccepted, IdleMs: int64(runtimeWait / time.Millisecond)}
}

func TestGatewaySettingRetiresWindowAndItsCheckedPasses(t *testing.T) {
	for _, test := range []struct {
		name             string
		stopDuringChange bool
		windowEndsFirst  bool
	}{
		{name: "replace"},
		{name: "stop after save", stopDuringChange: true},
		{name: "reopen the completed window's address", windowEndsFirst: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
			defer cancel()
			changed := make(chan iwire.GatewayChange, 1)
			waitFor := func(signal <-chan struct{}, operation string) {
				t.Helper()
				select {
				case <-signal:
				case reply := <-changed:
					t.Fatalf("edit replied before %s: %+v", operation, reply)
				case <-ctx.Done():
					t.Fatalf("waiting for %s: %v", operation, ctx.Err())
				}
			}
			waitPhase := func(reached func() bool, phase string) {
				t.Helper()
				tick := time.NewTicker(time.Millisecond)
				defer tick.Stop()
				for !reached() {
					select {
					case <-tick.C:
					case reply := <-changed:
						t.Fatalf("edit replied before %s: %+v", phase, reply)
					case <-ctx.Done():
						t.Fatalf("waiting for %s: %v", phase, ctx.Err())
					}
				}
			}

			dir := t.TempDir()
			r := testRights(t, dir)
			if err := r.install(iwire.ResourceActions, nil); err != nil {
				t.Fatal(err)
			}
			caller := inference.Subject{Account: r.owner, Program: r.operators[1]}
			if err := r.policy.Set(rwire.Subject{Account: caller.Account, Program: caller.Program}, inference.ActionHostManage, credentials.ResourceAccount, true); err != nil {
				t.Fatal(err)
			}
			entered, canceled, releaseRequest := make(chan struct{}), make(chan struct{}), make(chan struct{})
			checkEntered, releaseCheck := make(chan struct{}), make(chan struct{})
			var holdCheck atomic.Bool
			var opened atomic.Int32
			g := &gatewayControl{path: filepath.Join(dir, inferenceGatewayFile), report: func(err error) { t.Log(err) }}
			g.open = func(address string) (*gateway.Window, error) {
				opened.Add(1)
				return gateway.Listen(address, gateway.Config{
					Account: r.owner, Chat: gatewayRetirementFixtureChat{},
					Bind: func(net.Conn, time.Time) (gateway.Bound, error) { return foundingBound{subject: caller}, nil },
					Keys: func(_ context.Context, _ inference.Subject, key string) (gateway.Grant, string) {
						if key == "check-fixture" && holdCheck.CompareAndSwap(true, false) {
							close(checkEntered)
							select {
							case <-releaseCheck:
							case <-ctx.Done():
								return gateway.Grant{}, gateway.KeyUnavailable
							}
						}
						return gateway.Grant{}, gateway.KeyVerified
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
			o := &inferenceOperator{gateway: g, credentials: &runtimeCredentials{runtimeRights: r}, report: g.report}
			preflight := o.Gateway(ctx, caller)
			if preflight.Outcome != iwire.ListOutcomePage || preflight.Listening || preflight.Open || preflight.Revision == "" {
				t.Fatalf("private gateway preflight: %+v", preflight)
			}
			if err := g.start("127.0.0.1:0"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(g.stop)
			previous := g.window
			oldAddress, nextAddress := g.boundAddress(), freeLoopbackPort(t)
			if test.windowEndsFirst {
				nextAddress = oldAddress
			}
			before := o.Gateway(ctx, caller)
			if before.Outcome != iwire.ListOutcomePage || before.Revision != preflight.Revision || !before.Listening || before.Open || before.ListeningAddress != oldAddress {
				t.Fatalf("flag-supplied gateway status: %+v", before)
			}

			transport := &http.Transport{DisableKeepAlives: true}
			t.Cleanup(transport.CloseIdleConnections)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+oldAddress+"/v1/models", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer model-fixture")
			requestDone := make(chan struct{})
			go func() {
				defer close(requestDone)
				if reply, err := (&http.Client{Transport: transport}).Do(req); err == nil {
					_ = reply.Body.Close()
				}
			}()
			waitFor(entered, "the ordinary handler")
			head := http.Header{"Authorization": []string{"Bearer check-fixture"}}
			ws, _, err := websocket.Dial(ctx, "ws://"+oldAddress+"/v1/realtime?model=fixture", &websocket.DialOptions{HTTPHeader: head})
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()
			if _, _, err := ws.Read(ctx); err != nil {
				t.Fatal(err)
			}
			holdCheck.Store(true)
			checked := make(chan error, 1)
			go func() { checked <- g.recheck(ctx) }()
			waitFor(checkEntered, "the old window's checked callback")

			editCtx, cancelEdit := context.WithCancel(ctx)
			defer cancelEdit()
			startEdit := func() {
				go func() { changed <- o.SetGateway(editCtx, caller, before.Revision, true, nextAddress) }()
			}
			if test.windowEndsFirst {
				if err := previous.instance.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				startEdit()
			}
			waitFor(canceled, "old request cancellation")
			waitFor(requestDone, "old client disconnect")
			phase := func(checking bool) bool {
				g.mu.Lock()
				defer g.mu.Unlock()
				return g.window == previous && !previous.listening && previous.checking == checking
			}
			if !test.windowEndsFirst {
				cancelEdit()
				waitPhase(func() bool { return phase(true) }, "the retained window while its handler drains")
			}
			close(releaseRequest)
			if test.windowEndsFirst {
				waitFor(previous.served, "the window's terminal Serve receipt")
				if state := o.gatewayState(); state.Listening || state.ListeningAddress != "" || state.Revision != before.Revision || g.boundAddress() != "" || opened.Load() != 1 {
					t.Fatalf("completed window still looks open or restarted: %+v, %d opens", state, opened.Load())
				}
				startEdit()
			}
			waitPhase(func() bool { return phase(false) }, "the recheck seal after handler exit")
			cancelEdit()
			select {
			case reply := <-changed:
				t.Fatalf("setting settled before the old checked pass: %+v", reply)
			default:
			}
			staged := o.gatewayState()
			if !staged.Open || staged.Address != nextAddress || staged.Revision == before.Revision || staged.Listening || opened.Load() != 1 {
				t.Fatalf("durable setting and retained window disagree: %+v, %d opens", staged, opened.Load())
			}
			waiting, cancelWaiting := context.WithCancel(ctx)
			cancelWaiting()
			if reply := o.SetGateway(waiting, caller, staged.Revision, false, ""); reply.Outcome != iwire.EditOutcomeUnavailable || o.gatewayState() != staged {
				t.Fatalf("canceled edit changed the admitted setting: %+v", reply)
			}

			var stopped chan struct{}
			if test.stopDuringChange {
				stopped = make(chan struct{})
				go func() { g.stop(); close(stopped) }()
				waitPhase(func() bool {
					g.mu.Lock()
					defer g.mu.Unlock()
					return g.stopDone != nil
				}, "the controller stop seal")
				if reply := o.SetGateway(ctx, caller, staged.Revision, false, ""); reply.Outcome != iwire.EditOutcomeUnavailable {
					t.Fatalf("post-seal edit: %+v", reply)
				}
				select {
				case <-stopped:
					t.Fatal("stop returned before the old checked pass")
				default:
				}
			}
			close(releaseCheck)
			select {
			case err := <-checked:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("old recheck did not finish")
			}
			var reply iwire.GatewayChange
			select {
			case reply = <-changed:
			case <-ctx.Done():
				t.Fatal("admitted edit did not finish its retirement")
			}
			if test.stopDuringChange {
				waitFor(stopped, "controller stop")
				if reply.Outcome != iwire.EditOutcomeUnavailable || opened.Load() != 1 || o.gatewayState() != staged {
					t.Fatalf("stopped gateway reopened or changed the saved setting: %+v, %+v", reply, o.gatewayState())
				}
				return
			}
			if reply.Outcome != iwire.EditOutcomeApplied || reply.Revision != staged.Revision || g.boundAddress() != nextAddress || opened.Load() != 2 {
				t.Fatalf("admitted edit did not replace the retired window: %+v, %+v", reply, o.gatewayState())
			}
			if reply := o.SetGateway(ctx, caller, before.Revision, false, ""); reply.Outcome != iwire.EditOutcomeConflict || reply.Revision != staged.Revision {
				t.Fatalf("stale edit after replacement: %+v", reply)
			}
		})
	}
}
