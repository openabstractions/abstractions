package main

import (
	"context"
	"encoding/json"
	"fmt"

	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// revokeRuntime is a credentialsRuntime whose revoked names free at once, so
// a test can save a new key under a revoked name. start runs the runtime on
// the same state again after stop.
type revokeRuntime struct {
	options runtimeFlags
	stop    func()
}

func startRevokeRuntime(t *testing.T, options runtimeFlags) func() {
	t.Helper()
	skipWithoutScreenSession(t)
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

func newRevokeRuntime(t *testing.T) *revokeRuntime {
	t.Helper()
	options, _ := isolatedRuntime(t)
	options.credentialsTombstoneRetention = time.Nanosecond
	writeStateFile(t, filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n")
	endpoint, _, namespace, err := credentialsEndpoints(options)
	if err != nil || !strings.HasPrefix(namespace, "oa-runtime-") {
		t.Fatalf("test namespace %q: %v", namespace, err)
	}
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })
	return &revokeRuntime{options: options, stop: startRevokeRuntime(t, options)}
}

func (r *revokeRuntime) run(t *testing.T, stdin string, args ...string) error {
	t.Helper()
	out, diag, err := runCredentials(t, stdin, withRuntimeProgram(t, append(args, "--endpoint", r.options.endpoint, "--timeout", "30s"))...)
	if err != nil {
		return fmt.Errorf("%v: %w\n%s", args[0], err, out+diag)
	}
	return nil
}

func (r *revokeRuntime) add(t *testing.T, name string) {
	t.Helper()
	exe := testProgram(t)
	err := r.run(t, testCredentialSecret+"\n", "add", name, "--target", "127.0.0.1", "--for", "abstraction.download/http-execution@1", "--from-stdin", "--runtime-program", exe)
	requireUserScopeAdd(t, err, "")
}

// applyRule reads the test program's rule on the named key's Use: nil when
// none, else whether it permits.
func (r *revokeRuntime) applyRule(t *testing.T, name string) *bool {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	policy, err := client.NewVerified(r.options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := policy.ReadRuleContext(ctx, rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}, credentials.ActionApply, credentials.ResourceFor(name))
	if err != nil {
		t.Fatal(err)
	}
	if rule.Record == nil {
		return nil
	}
	permit := rule.Record.Rule.Permit
	return &permit
}

func TestRevokedKeyNameAsksAgain(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	r := newRevokeRuntime(t)
	exe := testProgram(t)
	r.add(t, "demo-secret")
	if err := r.run(t, "", "allow", "demo-secret", "--program", exe); err != nil {
		t.Fatal(err)
	}
	if err := r.run(t, "", "revoke", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	if rule := r.applyRule(t, "demo-secret"); rule != nil {
		t.Fatal("the permit outlived the revoked key")
	}
	r.add(t, "demo-secret")
	origin := newGatedOrigin(t, []byte("revoked name fixture bytes"))
	var out, diag strings.Builder
	err := downloadCommand(withRuntimeProgram(t, []string{origin.URL + "/new.bin", "--credential", "demo-secret", "--endpoint", r.options.endpoint, "--out", t.TempDir(), "--json", "--timeout", "90s"}), &out, &diag)
	if err == nil || !strings.Contains(err.Error(), "credential:not_permitted:demo-secret") {
		t.Fatalf("the new key was used without a question: %v", err)
	}
	if len(origin.authorizations()) != 0 {
		t.Fatal("the new key reached the target")
	}
	if len(pendingFirstUse(t, r.options)) == 0 {
		t.Fatal("the new key's first use raised no question")
	}
}

// Full control on one key holds every action of the bundle; Revoke removes
// each of them, so none reaches a key saved later under the name.
func TestRevokeRemovesFullControl(t *testing.T) {
	r := newRevokeRuntime(t)
	r.add(t, "demo-secret")
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	policy, err := client.NewVerified(r.options.endpoint, runtimeExpectation(t)).ResolveRightsOperatorV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	target, err := credentials.PrepareCredentialTarget("demo-secret")
	if err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	selector := rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: target}
	actions := grants.FullControlActions()
	read := func(action string) rwire.SelectorRuleRead {
		profile := credentials.NamedSecretResourceProfile
		if action == credentials.ActionApply {
			profile = credentials.ScopedUseResourceProfile
		}
		rule, err := policy.ReadSelectorRuleContext(ctx, subject, rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: action, ResourceProfile: profile}, Selector: selector})
		if err != nil {
			t.Fatal(err)
		}
		return rule
	}
	edit, err := policy.ApplyBundleContext(ctx, read(actions[0]).Revision, subject, credentials.FullControlBundle, selector, 0, "full control fixture")
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("full control not applied: %v", err)
	}
	if err := r.run(t, "", "revoke", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	for _, action := range actions {
		if read(action).Record != nil {
			t.Errorf("the %s permit outlived the revoked key", action)
		}
	}
}

// A permit written on a revoked name, after the revoke's Rights edit, never
// reaches the key saved next under that name.
func TestPermitAfterRevokeMissesTheNextKey(t *testing.T) {
	r := newRevokeRuntime(t)
	r.add(t, "demo-secret")
	if err := r.run(t, "", "revoke", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	policy, err := client.NewVerified(r.options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	subject := rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, credentials.ResourceFor("demo-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.SetRuleContext(ctx, rule.Revision, rightsclient.PolicyRule{Subject: subject, Action: credentials.ActionApply, Resource: credentials.ResourceFor("demo-secret"), Permit: true}); err != nil {
		t.Fatal(err)
	}
	r.add(t, "demo-secret")
	if rule := r.applyRule(t, "demo-secret"); rule != nil {
		t.Fatal("a permit written after the revoke reached the new key")
	}
}

func TestRotatedKeyKeepsItsPermits(t *testing.T) {
	r := newRevokeRuntime(t)
	r.add(t, "demo-secret")
	if err := r.run(t, "", "allow", "demo-secret", "--program", testProgram(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.run(t, testCredentialSecret+"\n", "rotate", "demo-secret", "--from-stdin", "--runtime-program", runtimeExpectation(t).Program); err != nil {
		t.Fatal(err)
	}
	if rule := r.applyRule(t, "demo-secret"); rule == nil || !*rule {
		t.Fatal("rotation lost the key's permit")
	}
}

func TestRevokeKeepsTheBlock(t *testing.T) {
	r := newRevokeRuntime(t)
	r.add(t, "demo-secret")
	if err := r.run(t, "", "allow", "demo-secret", "--program", testProgram(t), "--deny"); err != nil {
		t.Fatal(err)
	}
	if err := r.run(t, "", "revoke", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	if rule := r.applyRule(t, "demo-secret"); rule == nil || *rule {
		t.Fatal("revoking the key lost its block")
	}
}

// A stop between the revoke's intent and its Rights edit leaves the permit;
// the next start removes it, and Store under the name waits for nothing.
func TestRevokeIntentFinishesAtStart(t *testing.T) {
	r := newRevokeRuntime(t)
	r.add(t, "demo-secret")
	if err := r.run(t, "", "allow", "demo-secret", "--program", testProgram(t)); err != nil {
		t.Fatal(err)
	}
	r.stop()
	path := filepath.Join(r.options.stateDir, "credentials", "holder.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	pending := map[string]any{}
	for account, records := range state["accounts"].(map[string]any) {
		if record, ok := records.(map[string]any)["demo-secret"].(map[string]any); ok {
			record["state"] = "revoking"
			pending[account] = []string{"demo-secret"}
		}
	}
	state["permits_pending"] = pending
	if len(pending) == 0 {
		t.Fatal("the holder's state names no demo-secret")
	}
	state["version"] = 2
	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	startRevokeRuntime(t, r.options)
	r.add(t, "demo-secret")
	if rule := r.applyRule(t, "demo-secret"); rule != nil {
		t.Fatal("the next start kept the revoked key's permit")
	}
}
