//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A fresh account with the Claude and Codex integrations registered and
// enrolled, whose image verification outlasts each caller's deadline. The
// messaging facts preparation finishes after the first caller gives up, and
// the next caller reads the published facts with both agents in them.
func TestMessagePartyRefreshOutlivesCallerDeadline(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	for _, agent := range []struct{ name, title string }{{routingClaude, "Claude"}, {"oa-codex-integration", "Codex"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}

	// Every read verifies the image in full, and the first verification
	// waits until the first caller has given up.
	run.d.agentStamp = func(string) (applicationAgentStamp, error) {
		return applicationAgentStamp{}, errors.New("test: no stamp")
	}
	excluded := run.d.agentExcluded
	release := make(chan struct{})
	entered := make(chan struct{})
	var waited atomic.Bool
	run.d.agentExcluded = func(ctx context.Context, program, key string) (bool, error) {
		if waited.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		return excluded(ctx, program, key)
	}
	run.d.pendingLife = run.ctx
	run.d.roles.Store(nil)

	caller, cancel := context.WithCancel(run.ctx)
	go func() {
		select {
		case <-entered:
		case <-run.ctx.Done():
		}
		cancel()
	}()
	if err := run.d.refreshMessageParties(caller); !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: %v, want its own context's end", err)
	}
	run.d.partyRefreshMu.Lock()
	inFlight := run.d.partyRefresh
	run.d.partyRefreshMu.Unlock()
	if inFlight == nil {
		t.Fatal("the preparation ended with its first caller")
	}
	close(release)
	select {
	case <-inFlight.done:
	case <-run.ctx.Done():
		t.Fatal(run.ctx.Err())
	}
	if inFlight.err != nil {
		t.Fatal(inFlight.err)
	}
	roles := run.d.roles.Load()
	if roles == nil || roles.messaging == nil {
		t.Fatal("the preparation published no facts")
	}
	facts, err := run.d.currentMessagingFacts(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if facts != roles.messaging {
		t.Fatal("the next caller prepared the facts again")
	}
	enrolled := map[string]bool{}
	for _, agent := range facts.agents {
		enrolled[agent.name] = true
	}
	if !enrolled[routingClaude] || !enrolled["oa-codex-integration"] {
		t.Fatalf("published agents %v, want Claude and Codex", facts.agents)
	}
}

// A registration file written while the shared run reads the facts makes the
// run read them again and publish the settled facts, so its caller gets them.
func TestMessagePartyRefreshSettlesAfterMidRunChange(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	for _, agent := range []struct{ name, title string }{{routingClaude, "Claude"}, {"oa-codex-integration", "Codex"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.d.agentStamp = func(string) (applicationAgentStamp, error) {
		return applicationAgentStamp{}, errors.New("test: no stamp")
	}
	index := filepath.Join(run.d.v3.dir, "index.json")
	excluded := run.d.agentExcluded
	var changed atomic.Bool
	run.d.agentExcluded = func(ctx context.Context, program, key string) (bool, error) {
		if changed.CompareAndSwap(false, true) {
			b, err := os.ReadFile(index)
			if err != nil {
				return false, err
			}
			if err := os.WriteFile(index, append(b, '\n'), 0o600); err != nil {
				return false, err
			}
		}
		return excluded(ctx, program, key)
	}
	run.d.pendingLife = run.ctx
	run.d.roles.Store(nil)

	facts, err := run.d.refreshMessagePartyFacts(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !changed.Load() {
		t.Fatal("the registration file was not written during the run")
	}
	if len(facts.agents) < 2 {
		t.Fatalf("published agents %v, want Claude and Codex", facts.agents)
	}
	if err := facts.current(run.ctx); err != nil {
		t.Fatal(err)
	}
	if roles := run.d.roles.Load(); roles == nil || roles.messaging != facts {
		t.Fatal("the settled facts are not published")
	}
}

// Meta-holder preparations with no registration change read the published
// facts: 100 of them prepare the messaging facts at most once.
func TestMessagePartyDecisionsReusePublishedFacts(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	for _, agent := range []struct{ name, title string }{{routingClaude, "Claude"}, {"oa-codex-integration", "Codex"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.d.pendingLife = run.ctx
	rights := run.f.a.rights
	rights.applications = run.d
	before := run.d.partyPrepared.Load()
	for i := 0; i < 100; i++ {
		if err := rights.refreshApplicationRoles(run.ctx); err != nil {
			t.Fatal(i, err)
		}
	}
	if got := run.d.partyPrepared.Load() - before; got > 1 {
		t.Fatalf("100 decisions prepared the messaging facts %d times, want at most 1", got)
	}
}

// partyReuseRun is a runtime with the Claude and Codex integrations
// registered, enrolled and their messaging facts published.
func partyReuseRun(t *testing.T) (*selfRegisteredRun, map[string]string) {
	t.Helper()
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	helpers := map[string]string{}
	for _, agent := range []struct{ name, title string }{{routingClaude, "Claude"}, {"oa-codex-integration", "Codex"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
		helpers[agent.name] = helper
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.d.pendingLife = run.ctx
	run.f.a.rights.applications = run.d
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	return run, helpers
}

// partyAgentPublished reports whether the facts a decision reads list name.
// A refresh that fails publishes nothing, which lists no agent.
func partyAgentPublished(t *testing.T, run *selfRegisteredRun, name string) bool {
	t.Helper()
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		return false
	}
	roles := run.d.roles.Load()
	if roles == nil || roles.messaging == nil {
		return false
	}
	for _, agent := range roles.messaging.agents {
		if agent.name == name {
			return true
		}
	}
	return false
}

// A helper replaced by another file at its path ends its place in the
// published facts.
func TestMessagePartyReuseDropsReplacedImage(t *testing.T) {
	run, helpers := partyReuseRun(t)
	if !partyAgentPublished(t, run, "oa-codex-integration") {
		t.Fatal("Codex not published before the change")
	}
	other, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "whoami.exe"))
	if err != nil {
		t.Fatal(err)
	}
	// The replacement is a new file at the helper's path.
	if err := os.Remove(helpers["oa-codex-integration"]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helpers["oa-codex-integration"], other, 0o700); err != nil {
		t.Fatal(err)
	}
	if partyAgentPublished(t, run, "oa-codex-integration") {
		t.Fatal("a replaced image kept its published enrollment")
	}
}

// The person's withdrawn Allow (Deny) ends the agent's place in the facts.
func TestMessagePartyReuseDropsDeniedEnrollment(t *testing.T) {
	run, _ := partyReuseRun(t)
	if !partyAgentPublished(t, run, "oa-codex-integration") {
		t.Fatal("Codex not published before the change")
	}
	if err := run.f.a.book.Forget(agent1478Question(t, run, "oa-codex-integration").ID); err != nil {
		t.Fatal(err)
	}
	if partyAgentPublished(t, run, "oa-codex-integration") {
		t.Fatal("a denied enrollment kept its published place")
	}
}

// A Block of the message permit is read fresh by the pair check while the
// enrollment facts are reused.
func TestMessagePartyReuseReadsBlockFresh(t *testing.T) {
	run, helpers := partyReuseRun(t)
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	claude := rights.Subject{Account: policy.owner, Program: identity.NormalizeSubjectProgram(helpers[routingClaude])}
	if err := policy.policy.Set(claude, ActionApplicationMessage, "app:oa-codex-integration", true); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	if allowed, err := policy.messagingPairAllowed(run.ctx); err != nil || !allowed {
		t.Fatal("pair before Block", allowed, err)
	}
	if err := policy.policy.Set(claude, ActionApplicationMessage, "app:oa-codex-integration", false); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	if allowed, err := policy.messagingPairAllowed(run.ctx); err != nil || allowed {
		t.Fatal("pair after Block", allowed, err)
	}
}

// An unrelated admission generation bump (an image watch report) does not
// make a decision prepare the messaging facts again when the inputs and
// every enrollment still read as published.
func TestMessagePartyFactsStandReusesAfterUnrelatedGenerationBump(t *testing.T) {
	run, _ := partyReuseRun(t)
	run.d.agentAdmissionChangedElsewhere()
	before := run.d.partyPrepared.Load()
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	if got := run.d.partyPrepared.Load() - before; got != 0 {
		t.Fatalf("an unrelated generation bump prepared the facts %d times", got)
	}
}
