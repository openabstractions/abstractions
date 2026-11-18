package main

import (
	"context"
	"errors"
	"os"
	"os/user"
	"sync"
	"syscall"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// holdRightsFile opens the decision state's file of options with no sharing:
// every read of it is refused until release.
func holdRightsFile(t *testing.T, options runtimeFlags) (release func()) {
	t.Helper()
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	return holdFileUnshared(t, rightsDecisionPath(state))
}

// holdFileUnshared opens path with no sharing: every open of it is refused
// until release.
func holdFileUnshared(t *testing.T, path string) (release func()) {
	t.Helper()
	return holdFileSharing(t, path, 0)
}

// holdFileSharing opens path for reading with share: an open or a
// replacement share does not allow is refused until release.
func holdFileSharing(t *testing.T, path string, share uint32) (release func()) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := syscall.CreateFile(name, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { syscall.CloseHandle(held) })
	t.Cleanup(release)
	return release
}

// selfDecides decides action on resource for this test binary at the rights
// endpoint of options, past the resolver.
func selfDecides(t *testing.T, ctx context.Context, options runtimeFlags, action, resource string) (rightsclient.Decision, error) {
	t.Helper()
	_, endpoint, _, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	expected := runtimeExpectation(t)
	return rightsclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint, Server: &expected, Timeout: listen.DefaultFrameTimeout}).DecideContext(ctx, action, resource)
}

// A rules file another program holds at the start for twice the decision
// read budget opens in that start: the start reads it within the default
// call budget, and the first check after ready decides.
func TestARulesFileHeldBrieflyAtTheStartOpensInThatStart(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)()
	release := holdRightsFile(t, options)
	time.AfterFunc(slowRightsHold, release)
	startInferenceRuntime(t, options)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	if decision, err := selfDecides(t, ctx, options, grants.ApplicationReceiveAction, "app:other"); err != nil || decision.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("a check after a start that waited for the held file reads %+v %v, want not granted", decision, err)
	}
}

// A rules file another program holds past the runtime's start and past its
// ready leaves the permissions closed: a check reads unavailable and the
// resolver answers not ready, never a No. Once the holder lets go the run
// stops in order and ends with start again (exit 7) and its one line, and a
// fresh start counts the Allow saved before.
func TestARulesFileHeldPastTheStartStartsTheRuntimeAgain(t *testing.T) {
	options, _ := isolatedRuntime(t)
	stop := startInferenceRuntime(t, options)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	exe := testProgram(t)
	operator, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil || page.Outcome != rwire.PolicyPageOutcomePage {
		t.Fatalf("list policy: %+v %v", page, err)
	}
	allow := rwire.PolicyRule{Subject: rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(exe)}, Action: grants.ApplicationReceiveAction, Resource: "app:editor", Permit: true}
	if edit, err := operator.SetRuleContext(ctx, page.Revision, allow); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("allow: %+v %v", edit, err)
	}
	stop()

	release := holdRightsFile(t, options)
	run, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	ready := make(chan struct{})
	ended := make(chan error, 1)
	go func() { ended <- runRuntimeReady(run, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("a start with the rules file held ended: %v", err)
	case <-ctx.Done():
		t.Fatal("a start with the rules file held did not read ready")
	}
	if _, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(ctx, client.Requirements{}); !resolvedNotReady(err) {
		t.Fatalf("the permissions resolved while their file was held: %v", err)
	}
	for _, resource := range []string{"app:editor", "app:other"} {
		if decision, err := selfDecides(t, ctx, options, grants.ApplicationReceiveAction, resource); err != nil || decision.Outcome != rwire.DecisionOutcomeUnavailable {
			t.Fatalf("a check on %s while the file was held read %+v %v, want unavailable", resource, decision, err)
		}
	}
	select {
	case err := <-ended:
		t.Fatalf("the run ended while the rules file was held: %v", err)
	default:
	}
	release()
	select {
	case err = <-ended:
	case <-ctx.Done():
		t.Fatal("the run did not end once the rules file was let go")
	}
	var exit *oasetup.ExitError
	if !errors.As(runtimeExit(err), &exit) || exit.Code != oasetup.ExitStartAgain || err.Error() != "The permission list can be read now. Run the command again to use it." {
		t.Fatalf("the run ended with %v, want start again", err)
	}

	startInferenceRuntime(t, options)
	if decision, err := selfDecides(t, ctx, options, grants.ApplicationReceiveAction, "app:editor"); err != nil || decision.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow saved before the hold reads %+v %v, want permitted", decision, err)
	}
	if decision, err := selfDecides(t, ctx, options, grants.ApplicationReceiveAction, "app:other"); err != nil || decision.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("a check without a rule reads %+v %v, want not granted", decision, err)
	}
}

// A rules file another program holds while the runtime registers its
// actions as it listens leaves the permissions not ready, never a No. Once
// the holder lets go the run ends with start again (exit 7).
func TestARulesFileHeldWhenTheRuntimeListensStartsTheRuntimeAgain(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)()
	var release func()
	before := runtimeListening
	t.Cleanup(func() { runtimeListening = before })
	runtimeListening = func(stateDir string) {
		before(stateDir)
		if stateDir == options.stateDir && release == nil {
			release = holdRightsFile(t, options)
		}
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	run, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	ready := make(chan struct{})
	ended := make(chan error, 1)
	go func() { ended <- runRuntimeReady(run, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("a start with the rules file held when it listened ended: %v", err)
	case <-ctx.Done():
		t.Fatal("a start with the rules file held when it listened did not read ready")
	}
	if _, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(ctx, client.Requirements{}); !resolvedNotReady(err) {
		t.Fatalf("the permissions resolved while their file was held: %v", err)
	}
	release()
	var err error
	select {
	case err = <-ended:
	case <-ctx.Done():
		t.Fatal("the run did not end once the rules file was let go")
	}
	if !errors.Is(err, errStartAgain) || err.Error() != "The permission list can be read now. Run the command again to use it." {
		t.Fatalf("the run ended with %v, want start again", err)
	}
}

// A permission list another program reads without sharing its replacement,
// as a backup or indexing program does, fails a write of the start at the
// rename, and the start counts the list as held.
func TestARulesFileReadWithoutSharingItsReplacementIsHeld(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := composeRightsBeforeLoad(ctx, options)
	closeRightsAtCleanup(t, r)
	if err != nil || r == nil || r.policyOutage {
		t.Fatalf("compose rights: %v", err)
	}
	t.Cleanup(r.close)
	release := holdFileSharing(t, r.path, syscall.FILE_SHARE_READ)
	err = r.policy.RegisterActions([]string{"fixture.held/write"})
	release()
	if err == nil || !r.heldOnFile(err) {
		t.Fatalf("a write of a list another program reads: %v, want held", err)
	}
}

// resolvedNotReady reports a resolution the runtime answered not ready.
func resolvedNotReady(err error) bool {
	var refused *client.ResolutionError
	if !errors.As(err, &refused) {
		return false
	}
	status, known := refused.Refusal()
	return known && status == client.ResolutionStatusNotReady
}

// A rules file held at the start is a state that reads later; a damaged one
// stays refused for the run and never starts the runtime again.
func TestOnlyAnUnreadRulesFileOpensLater(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)()
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	compose := func() *runtimeRights {
		t.Helper()
		// A start has no deadline of its own; it reads within rightsStartRead.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r, err := composeRightsBeforeLoad(ctx, options)
		closeRightsAtCleanup(t, r)
		if err != nil || r == nil {
			t.Fatalf("compose rights: %v", err)
		}
		t.Cleanup(r.close)
		return r
	}
	for _, c := range []struct {
		err   error
		later bool
	}{
		{errors.Join(cas.ErrRefused, syscall.Errno(32)), true},
		{&os.PathError{Op: "open", Path: "decisions.json", Err: syscall.Errno(32)}, true},
		{context.DeadlineExceeded, true},
		{errors.Join(cas.ErrRefused, syscall.ERROR_ACCESS_DENIED), false},
		{rights.ErrDecisionStateMissing, false},
	} {
		if notReadYet(c.err) != c.later {
			t.Errorf("%v opens later: %v, want %v", c.err, !c.later, c.later)
		}
	}
	release := holdRightsFile(t, options)
	held := compose()
	release()
	if !held.policyOutage || held.unreadYet == nil {
		t.Fatalf("a held rules file: outage %v, unread %v", held.policyOutage, held.unreadYet)
	}
	if err := os.WriteFile(rightsDecisionPath(state), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	damaged := compose()
	if !damaged.policyOutage || damaged.unreadYet != nil {
		t.Fatalf("a damaged rules file: outage %v, unread %v", damaged.policyOutage, damaged.unreadYet)
	}
}
