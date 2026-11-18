//go:build oa_identitytest && windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// An unsigned update of the runtime's own program drops every permit of its
// path, the runtime's hosted credential apply permit included. A start
// restores that automatic permit for each enabled hosted host that names a
// credential; a permit the person removed stays absent, and another program
// at a different path gets none.
func TestUpdatedUnsignedRuntimeRestoresHostedApplyPermit(t *testing.T) {
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	// The runtime lies in a folder only machine owners can change, as
	// Program Files is on a real installation.
	tools := filepath.Join(t.TempDir(), "Tools")
	rights.RightsTestMachineOwnedFolder(t, tools)
	runtimePath, otherPath := filepath.Join(tools, "openabstractions.exe"), filepath.Join(tools, "Other.exe")
	installPublisherApp(t, runtimePath, publisherAppBuild(t, self, "runtime-1"))
	installPublisherApp(t, otherPath, publisherAppBuild(t, self, "other-1"))

	const name = "hosted-update-fixture"
	const target = "hosted-update.invalid"
	entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible,
		Base: "https://" + target, Credential: name, Profiles: []string{"chat"}}
	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	newHolder := func(t *testing.T) *credentials.Holder {
		t.Helper()
		holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}},
			Namespace: name, Now: func() time.Time { return now }, TombstoneRetention: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return holder
	}
	actions := []string{credentials.ActionApply, inference.ActionHostManage, inference.ActionComplete, ActionProviderManage}
	resource := credentials.ResourceFor(name)

	// start runs the runtime's start hook after install/installContext.
	start := func(state string, p *runtimeProviders, holder *credentials.Holder) (*runtimeRights, *inferenceOperator) {
		t.Helper()
		r := testRights(t, state)
		r.operators = []string{runtimePath, otherPath}
		if err := r.install(actions, nil); err != nil {
			t.Fatal(err)
		}
		op := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r, holder: holder}, providers: p,
			report: func(err error) { t.Error(err) }}
		writeHostedApplyRules(context.Background(), op, p)()
		return r, op
	}
	providers := func(state string) *runtimeProviders {
		t.Helper()
		dir := filepath.Join(state, "providers")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := &runtimeProviders{dir: dir, disabledPath: filepath.Join(state, "disabled.json"),
			supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
			report: func(err error) { t.Error(err) }}
		_, revision, err := p.read()
		if err != nil {
			t.Fatal(err)
		}
		if added := p.add(revision, newHostFile(entry, declaredByOperator)); added.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatalf("write inert hosted declaration: %s", added.Outcome)
		}
		return p
	}
	saveKey := func(t *testing.T, r *runtimeRights, op *inferenceOperator, holder *credentials.Holder) cwire.Subject {
		t.Helper()
		saver := cwire.Subject{Account: r.owner, Program: otherPath}
		result := holder.Store(saver, "", cwire.Registration{Name: name, Kind: "bearer",
			Scope: cwire.Scope{Targets: []string{target}, Consumers: []string{router.CredentialConsumer}}, Secret: []byte("inert test value")})
		if result.Outcome != cwire.StoreOutcomeStored {
			t.Fatalf("save fixture credential: %s", result.Outcome)
		}
		if err := op.credentialStored(context.Background(), saver, name); err != nil {
			t.Fatal(err)
		}
		return saver
	}
	// checkApply pins the running program's image and checks the operator is
	// allowed credentials/apply for its saved hosted credential.
	checkApply := func(t *testing.T, r *runtimeRights) {
		t.Helper()
		peer, stop := connectPublisherApp(t, runtimePath)
		defer stop()
		if err := r.Require(asServing(context.Background()), peer, credentials.ActionApply, resource); err != nil {
			t.Fatalf("runtime operator not allowed credentials/apply: %v", err)
		}
	}

	t.Run("first check after update cannot read", func(t *testing.T) {
		state := t.TempDir()
		holder := newHolder(t)
		p := providers(state)
		r, op := start(state, p, holder)
		saveKey(t, r, op, holder)
		checkApply(t, r)
		r.close()

		installPublisherApp(t, runtimePath, publisherAppBuild(t, self, "runtime-2"))
		r, _ = start(state, p, holder)
		defer r.close()
		identity.IdentityTestFailCodeCheck(t, runtimePath, 1)
		peer, stop := connectPublisherApp(t, runtimePath)
		err := r.Require(asServing(context.Background()), peer, credentials.ActionApply, resource)
		stop()
		// The start settled the pin to the updated file, so the same bytes
		// hold the pin although this check's signature reading failed.
		if err != nil || identity.IdentityTestCodeCheckFailuresLeft(runtimePath) != 0 {
			t.Fatalf("a first check that could not read the program: %v", err)
		}
		checkApply(t, r)
	})

	t.Run("restored after update", func(t *testing.T) {
		state := t.TempDir()
		holder := newHolder(t)
		p := providers(state)
		r, op := start(state, p, holder)
		saveKey(t, r, op, holder)
		subject := rwire.Subject{Account: r.owner, Program: runtimePath}
		if read := r.policy.ReadRule(subject, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit {
			t.Fatalf("first save did not write the hosted apply permit: %+v", read)
		}
		checkApply(t, r)
		r.close()

		installPublisherApp(t, runtimePath, publisherAppBuild(t, self, "runtime-2"))
		r, _ = start(state, p, holder)
		defer r.close()
		if read := r.policy.ReadRule(subject, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit {
			t.Fatalf("start after the update did not restore the hosted apply permit: %+v", read)
		}
		checkApply(t, r)
		if read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: otherPath}, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("another program at a different path got the hosted apply permit: %+v", read)
		}
	})

	t.Run("person removed permit stays absent", func(t *testing.T) {
		state := t.TempDir()
		holder := newHolder(t)
		p := providers(state)
		r, op := start(state, p, holder)
		saver := saveKey(t, r, op, holder)
		subject := rwire.Subject{Account: r.owner, Program: runtimePath}
		current := r.policy.ReadRule(subject, credentials.ActionApply, resource)
		if current.Outcome != rwire.RuleReadOutcomeFound || current.Record == nil || !current.Record.Rule.Permit {
			t.Fatalf("first save did not write the hosted apply permit: %+v", current)
		}
		checkApply(t, r)
		removed, err := r.policy.ChangeRuleContext(context.Background(), current.Revision, subject, credentials.ActionApply, resource,
			rights.RuleEdit{By: rwire.Subject{Account: saver.Account, Program: saver.Program}, Exact: true}, context.Background().Err)
		if err != nil || removed.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("remove exact hosted apply permit: %s, %v", removed.Outcome, err)
		}
		if read := r.policy.ReadRule(subject, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("remove did not clear the exact policy target: %+v", read)
		}
		r.close()

		installPublisherApp(t, runtimePath, publisherAppBuild(t, self, "runtime-3"))
		r, _ = start(state, p, holder)
		defer r.close()
		if read := r.policy.ReadRule(subject, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("start after the update restored the person's removed apply permit: %+v", read)
		}
		if read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: otherPath}, credentials.ActionApply, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("another program at a different path got the hosted apply permit: %+v", read)
		}
	})
}
