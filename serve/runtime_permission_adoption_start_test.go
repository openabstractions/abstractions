package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Run the ordinary startup and stop through its readiness callback. The
// fixture's state, pipes and credential namespace all belong to this start.
func observePermissionAdoptionStartup(t *testing.T, options runtimeFlags, observe func(*runtimeRights)) {
	t.Helper()
	writeStateFile(t, filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n")
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	var policy *runtimeRights
	composed := options.composedRights
	options.composedRights = func(r *runtimeRights) {
		policy = r
		if composed != nil {
			composed(r)
		}
	}
	ready := errors.New("test stopped after the runtime became ready")
	err := runRuntimeReady(ctx, options, func() error {
		if policy == nil {
			t.Fatal("runtime reached readiness without its rights policy")
		}
		observe(policy)
		return ready
	})
	if !errors.Is(err, ready) {
		t.Fatalf("startup ended before readiness: %v", err)
	}
}

func TestPermissionAdoptionRecordsFreshBeforeRightsComposition(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	options.composedRights = func(r *runtimeRights) {
		marker, err := r.readMarkerContext(t.Context())
		if err != nil || !slices.Contains(marker.Applied, automaticPermissionAdoption) {
			t.Errorf("the fresh-account entry was not present when Rights composed: %v", err)
		}
		for _, path := range []string{r.path, filepath.Join(nativeRegistrationPath(options.stateDir), "index.json")} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s existed before the first account check finished: %v", filepath.Base(path), err)
			}
		}
	}
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		if marker := readMarker(t, r); !slices.Contains(marker.Applied, automaticPermissionAdoption) {
			t.Fatal("the fresh runtime did not retain the adoption entry")
		}
	})
}

func TestPermissionAdoptionResumesInterruptedFirstPolicySave(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	data, err := markerBytes(map[appliedRule]bool{automaticPermissionAdoption: true})
	if err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, filepath.Join(options.stateDir, "rights", defaultsMarkerFile), string(data))
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		if r.policyOutage || !r.policy.StateRequired || r.policy.CheckState(t.Context()) != nil {
			t.Fatal("the interrupted first start did not finish its first policy save")
		}
		if catalogue, err := r.policy.Catalogue(); err != nil || !slices.Contains(catalogue, host.ConfigKeyReadAction) {
			t.Fatalf("normal runtime actions are unavailable after first start: %v", err)
		}
		if marker := readMarker(t, r); !slices.Contains(marker.Applied, automaticPermissionAdoption) {
			t.Fatal("first policy save lost the adoption entry")
		}
	})
}

func TestPermissionAdoptionDoesNotSavePolicyAfterFreshMarkerDisappears(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	state := options.stateDir
	writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
	var owner *runtimeRights
	options.composedRights = func(r *runtimeRights) {
		owner = r
		if !r.adoptionInitialize {
			t.Fatal("fixture did not reach the first policy save")
		}
		if err := os.Remove(r.marker); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	ready := false
	err := runRuntimeReady(ctx, options, func() error {
		ready = true
		return errors.New("test stopped after the runtime became ready")
	})
	if owner == nil || err == nil || ready {
		t.Fatalf("startup continued after its marker disappeared: %v", err)
	}
	for _, path := range []string{owner.path, owner.marker, rights.AuditPathFor(owner.path)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("startup wrote %s without the marker: %v", filepath.Base(path), err)
		}
	}
}

func TestPermissionAdoptionStopsBeforePublishingWhenFirstPolicySaveFails(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	state := options.stateDir
	writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
	var owner *runtimeRights
	var markerBefore []byte
	options.composedRights = func(r *runtimeRights) {
		owner = r
		if !r.adoptionInitialize {
			t.Fatal("fixture did not reach the first policy save")
		}
		var err error
		markerBefore, err = os.ReadFile(r.marker)
		if err != nil {
			t.Fatal(err)
		}
		// Fail the actual initializer's CAS open after the marker has committed
		// and the policy loader has released its existing lock.
		lock := r.path + ".lock"
		if err := os.Remove(lock); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Mkdir(lock, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	ready := false
	err := runRuntimeReady(ctx, options, func() error {
		ready = true
		return errors.New("test stopped after the runtime became ready")
	})
	var failed *os.PathError
	if owner == nil || err == nil || ready || !strings.Contains(err.Error(), "rights: initialize the new policy") ||
		!errors.As(err, &failed) || filepath.Base(failed.Path) != filepath.Base(owner.path+".lock") {
		t.Fatalf("startup did not stop at the initial policy save: %v", err)
	}
	for _, path := range []string{owner.path, rights.AuditPathFor(owner.path), filepath.Join(state, "rights", "removal-rules-withdrawn")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("startup wrote %s after the first save failed: %v", filepath.Base(path), err)
		}
	}
	if got, err := os.ReadFile(owner.marker); err != nil || !bytes.Equal(got, markerBefore) {
		t.Errorf("startup wrote a receipt or changed the first-start marker: %v", err)
	}
	// This case took under 400ms in focused Windows runs. The existing
	// one-second cap gives the local Describe probe over 600ms of margin.
	const endpointAbsenceProbeWait = time.Second
	call, stop := context.WithTimeout(ctx, endpointAbsenceProbeWait)
	defer stop()
	if got, err := client.New("").DescribeEndpoint(call, owner.endpoint); err == nil && got.Outcome == fwire.DescriptionOutcomeDescribed {
		t.Error("the runtime published a Rights endpoint after the first save failed")
	}
}

func TestPermissionAdoptionMissingMarkerStillRegistersActions(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	fixture := testRights(t, options.stateDir)
	t.Cleanup(fixture.close)
	program := filepath.Join(options.stateDir, "inert-inventory")
	if filepath.Ext(fixture.operators[0]) == ".exe" {
		program += ".exe"
	}
	subject := rwire.Subject{Account: fixture.owner, Program: program}
	const action = ActionInventoryProvide
	if err := fixture.policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	targets := []struct {
		resource string
		permit   bool
		outcome  rwire.DecisionOutcome
		before   *rwire.RuleRecord
	}{
		{resource: ResourceStore("existing-block"), outcome: rwire.DecisionOutcomeDenied},
		{resource: ResourceStore("existing-permit"), permit: true, outcome: rwire.DecisionOutcomePermitted},
	}
	for i := range targets {
		target := &targets[i]
		if err := fixture.policy.Set(subject, action, target.resource, target.permit); err != nil {
			t.Fatal(err)
		}
		found := fixture.policy.ReadRule(subject, action, target.resource)
		if found.Outcome != rwire.RuleReadOutcomeFound || found.Record == nil {
			t.Fatalf("fixture lacked the saved rule for %s: %+v", target.resource, found)
		}
		target.before = found.Record
	}
	catalogue, err := fixture.policy.Catalogue()
	if err != nil || slices.Contains(catalogue, host.ConfigKeyReadAction) {
		t.Fatalf("fixture does not distinguish an action registered at startup: %v", err)
	}
	fixture.close()

	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		if _, err := os.Lstat(r.marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("startup recreated the missing marker: %v", err)
		}
		for _, target := range targets {
			if got := r.policy.ReadRule(subject, action, target.resource); got.Outcome != rwire.RuleReadOutcomeFound || !reflect.DeepEqual(got.Record, target.before) {
				t.Errorf("startup changed the existing rule for %s: %+v", target.resource, got)
			}
			if got := r.policy.Decide(subject, action, target.resource); got.Outcome != target.outcome {
				t.Errorf("existing rule %s decided %s, want %s", target.resource, got.Outcome, target.outcome)
			}
		}
		op := rwire.Subject{Account: r.owner, Program: r.operators[0]}
		if got := r.policy.ReadRule(op, host.ConfigEditAction, host.ConfigEditResource); got.Outcome == rwire.RuleReadOutcomeFound {
			t.Errorf("startup added an automatic installation rule: %+v", got)
		}
		if got, err := r.policy.Catalogue(); err != nil || !slices.Contains(got, host.ConfigKeyReadAction) {
			t.Errorf("running Rights did not register the composed action: %v", err)
		}
	})
}

func TestPermissionAdoptionKeepsStartupOutageThroughRestore(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	for _, tc := range []struct {
		name          string
		otherRecord   bool
		adoptedMarker bool
		otherReceipt  bool
		unreadable    bool
	}{
		{name: "missing policy with prior state", otherRecord: true},
		{name: "unreadable policy", unreadable: true},
		{name: "adoption entry with prior state", adoptedMarker: true, otherRecord: true},
		{name: "adoption entry with an earlier receipt", adoptedMarker: true, otherReceipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			state := options.stateDir
			writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
			fixture := testRights(t, state)
			t.Cleanup(fixture.close)
			subject := rwire.Subject{Account: fixture.owner, Program: fixture.operators[0]}
			action, resource := rights.ActionApplicationRegisterSelf, rights.ResourceAccount
			if err := fixture.policy.RegisterActions([]string{action}); err != nil {
				t.Fatal(err)
			}
			if got := fixture.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("fixture target did not have an account default: %+v", got)
			}
			if err := fixture.policy.Set(subject, action, resource, false); err != nil {
				t.Fatal(err)
			}
			restored, err := os.ReadFile(fixture.path)
			if err != nil {
				t.Fatal(err)
			}
			fixture.close()
			// These are the fixture's earlier policy bytes, available only to
			// the simulated restoration, never to the starting runtime.
			if err := os.Remove(fixture.path); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(rights.AuditPathFor(fixture.path)); err != nil {
				t.Fatal(err)
			}
			if tc.otherRecord {
				writeStateFile(t, filepath.Join(state, oasetup.DisabledDeclarationsFile), `[]`)
			}
			if tc.unreadable {
				writeStateFile(t, fixture.path, "{")
			}
			checkAbsent := func(path string) {
				t.Helper()
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected startup record %s: %v", filepath.Base(path), err)
				}
			}
			var markerBefore []byte
			if tc.adoptedMarker {
				applied := map[appliedRule]bool{automaticPermissionAdoption: true}
				if tc.otherReceipt {
					applied[appliedRule{subject.Program, action, resource}] = true
				}
				markerBefore, err = markerBytes(applied)
				if err != nil {
					t.Fatal(err)
				}
				writeStateFile(t, fixture.marker, string(markerBefore))
			} else {
				checkAbsent(fixture.marker)
			}
			checkMarker := func() {
				t.Helper()
				if !tc.adoptedMarker {
					checkAbsent(fixture.marker)
					return
				}
				if got, err := os.ReadFile(fixture.marker); err != nil || !bytes.Equal(got, markerBefore) {
					t.Errorf("the outage changed the earlier marker: %v", err)
				}
			}
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			var owner *runtimeRights
			options.composedRights = func(r *runtimeRights) { owner = r }
			ready, done := make(chan struct{}), make(chan error, 1)
			go func() {
				done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil })
			}()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("startup during the policy outage: %v", err)
			case <-time.After(runtimeWait):
				cancel()
				if err := awaitStopped(t, done, "runtime"); err != nil {
					t.Error(err)
				}
				t.Fatal("runtime did not become ready with a policy outage")
			}
			stop := sync.OnceFunc(func() {
				cancel()
				if err := awaitStopped(t, done, "runtime"); err != nil {
					t.Error(err)
				}
			})
			defer stop()
			if owner == nil || !owner.policyOutage || !owner.policy.StateRequired {
				t.Fatal("the runtime did not retain an explicit policy outage")
			}
			if got, err := client.New("").DescribeEndpoint(ctx, options.configEndpoint); err != nil || got.Outcome != fwire.DescriptionOutcomeDescribed {
				t.Fatalf("configuration was unavailable with Rights down: %+v %v", got, err)
			}
			resolver := resolution.NewClient(options.endpoint, 2*time.Second)
			resolve := func(capability, contract string) fwire.ResolveResult {
				t.Helper()
				got, err := resolver.Resolve(ctx, fwire.ResolveRequest{Capability: capability, Contracts: []string{contract}, Guarantees: []string{}, Scope: fwire.ScopeLocal})
				if err != nil {
					t.Fatalf("resolve %s: %v", contract, err)
				}
				return got
			}
			checkOutage := func() {
				t.Helper()
				for _, contract := range []string{"abstraction.rights/authorization@1", "abstraction.rights/operator@1"} {
					if got := resolve("abstraction.rights", contract); got.Status.String() != "not_ready" {
						t.Errorf("Rights resolved during the outage: %+v", got)
					}
				}
				if got := owner.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable {
					t.Errorf("decision during the outage: %+v", got)
				}
				if got := owner.policy.ReadRule(subject, action, resource); got.Outcome != rwire.RuleReadOutcomeUnavailable {
					t.Errorf("saved rule read during the outage: %+v", got)
				}
				if got := owner.CheckBatchContext(ctx, subject, rwire.CheckBatchRequest{}); got.Outcome != rwire.BatchCheckOutcomeUnavailable || got.Revision != "" {
					t.Errorf("batch during the outage: %+v", got)
				}
				if _, err := owner.policy.Catalogue(); err == nil {
					t.Error("the actions catalogue was available during the outage")
				}
				if revision, definitions, bundles, err := owner.policy.DefinitionSnapshotContext(ctx); err == nil || revision != "" || len(definitions) != 0 || len(bundles) != 0 {
					t.Error("stored definitions or revision were available during the outage")
				}
			}
			checkOutage()
			if err := owner.policy.RegisterActions([]string{host.ConfigKeyReadAction}); err == nil {
				t.Error("an action was registered during the outage")
			}
			if err := owner.policy.EnableRevisionDecisions("openabstractions.user-runtime.rights/v1"); err == nil {
				t.Error("a revision was initialized during the outage")
			}
			if err := owner.policy.Set(subject, action, resource, true); err == nil {
				t.Error("a rule was saved during the outage")
			}
			checkMarker()
			checkAbsent(rights.AuditPathFor(owner.path))
			checkAbsent(filepath.Join(state, "rights", "removal-rules-withdrawn"))
			if tc.unreadable {
				if got, err := os.ReadFile(owner.path); err != nil || !bytes.Equal(got, []byte("{")) {
					t.Fatalf("startup changed the unreadable policy: %q %v", got, err)
				}
			} else {
				checkAbsent(owner.path)
			}
			if err := os.WriteFile(owner.path, restored, 0o600); err != nil {
				t.Fatal(err)
			}
			checkOutage()
			checkMarker()
			checkAbsent(rights.AuditPathFor(owner.path))
			if got, err := os.ReadFile(owner.path); err != nil || !bytes.Equal(got, restored) {
				t.Fatalf("the running outage owner changed restored bytes: %v", err)
			}
			stop()
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if r.policyOutage || r.policy.CheckState(t.Context()) != nil {
					t.Fatal("restarting did not use the restored policy")
				}
				if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
					t.Errorf("the restored Block did not decide: %+v", got)
				}
				if !tc.adoptedMarker {
					checkAbsent(r.marker)
				}
			})
		})
	}
}
