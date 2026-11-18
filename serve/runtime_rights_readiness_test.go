package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// While the policy file is unreadable, the resolver reports the rights
// decision and operator contracts not_ready; once the file is back they
// resolve again. Configuration, which no rule gates, resolves throughout.
func TestRightsReadinessFollowsThePolicyFile(t *testing.T) {
	options := gatedRuntime(t)
	resolver := resolution.NewClient(options.endpoint, 2*time.Second)
	status := func(contract string) string {
		t.Helper()
		capability := contract[:len("abstraction.rights")]
		if contract == "abstraction.config/reader@1" {
			capability = "abstraction.config"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		result, err := resolver.Resolve(ctx, wire.ResolveRequest{Capability: capability, Contracts: []string{contract}, Guarantees: []string{}, Scope: wire.ScopeLocal})
		if err != nil {
			t.Fatalf("resolve %s: %v", contract, err)
		}
		return result.Status.String()
	}
	await := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			decision, operator := status("abstraction.rights/authorization@1"), status("abstraction.rights/operator@1")
			if decision == want && operator == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("rights readiness %s and %s, want %s", decision, operator, want)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	await("resolved")
	policy := filepath.Join(options.stateDir, "rights", "decisions.json")
	if err := os.Rename(policy, policy+".moved"); err != nil {
		t.Fatal(err)
	}
	await("not_ready")
	if got := status("abstraction.config/reader@1"); got != "resolved" {
		t.Fatalf("configuration during a policy outage: %s", got)
	}
	if err := os.Rename(policy+".moved", policy); err != nil {
		t.Fatal(err)
	}
	await("resolved")
}

// A command that needs the rights operator waits while the runtime answers
// not_ready, and goes on once the policy file reads again. A caller whose time
// ends first gets that answer.
func TestACommandWaitsWhileTheRightsOperatorIsNotReady(t *testing.T) {
	options := gatedRuntime(t)
	machine := fixtureMachine(t, options.endpoint)
	policy := filepath.Join(options.stateDir, "rights", "decisions.json")
	if err := os.Rename(policy, policy+".moved"); err != nil {
		t.Fatal(err)
	}
	ended, end := context.WithCancel(testContext(t))
	answers := 0
	resolve := func(refused func()) func(context.Context) (*rightsclient.Operator, error) {
		return func(ctx context.Context) (*rightsclient.Operator, error) {
			operator, err := machine.ResolveRightsOperator(ctx, client.Requirements{})
			if err != nil {
				answers++
				refused()
			}
			return operator, err
		}
	}
	// The runtime sees the move by its own watch of the folder.
	for {
		if _, err := machine.ResolveRightsOperator(testContext(t), client.Requirements{}); err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var refusal *client.ResolutionError
	if _, err := whileNotReady(ended, resolve(end)); !errors.As(err, &refusal) || refusal.Status != "not_ready" {
		t.Fatalf("a caller whose time ended: %v", err)
	}
	answers = 0
	operator, err := whileNotReady(testContext(t), resolve(func() {
		if answers == 1 {
			if err := os.Rename(policy+".moved", policy); err != nil {
				t.Error(err)
			}
		}
	}))
	if err != nil || operator == nil || answers == 0 {
		t.Fatalf("after %d not_ready answers: %v", answers, err)
	}
}
