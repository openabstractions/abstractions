//go:build windows

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

const (
	borrowRelayFixtureProgram = "OA_X14_RELAY_FIXTURE_PROGRAM"
	borrowRelayFixtureOutcome = "OA_X14_RELAY_FIXTURE_OUTCOME"
	borrowRelayFixtureModel   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestBorrowRuntimeRelayRequiresCurrentSupervisedOccurrence(t *testing.T) {
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()

	flags, _ := isolatedRuntime(t)
	rights := testRights(t, flags.stateDir)
	rights.endpoint = testPipe("oa-x14-borrow-relay", "rights")
	config, configKey := isolatedConfigStore(flags.stateDir)
	sink, logs, err := runtimeLogSink(flags.out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	options := host.Options{
		Endpoint:             flags.endpoint,
		LogEndpoint:          flags.logEndpoint,
		ConfigEndpoint:       flags.configEndpoint,
		Sink:                 sink,
		ConfigStore:          config,
		ConfigUserKey:        configKey,
		ConfigWithoutMachine: true,
	}
	if err := rights.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := rights.installContext(ctx, options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}

	// Supply only the fixture's installation and inventory. The real runtime
	// decides standing, writes the rule, and enforces the supervised occurrence.
	machine := installedPerMachine(t)
	program := copyTestBinaryTo(t, machine, residencyProgram)
	borrower := filepath.Join(machine, "modelhostd.exe")
	inventory := filepath.Join(machine, "inventoryd.exe")
	lender := &providerSupervisor{file: providerFile{Source: declarationSourceInstallation,
		Declaration: providerDeclaration{Name: residencyName, Program: program, Contracts: []string{storageLoan}}}}
	providers := &runtimeProviders{supervisors: map[string]*providerSupervisor{
		residencyName: lender,
		modelHostName: {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: modelHostName, Program: borrower}}},
		"local-stores": {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: "local-stores", Program: inventory, Contracts: []string{storageInventorySource}}}},
	}}
	borrow := &runtimeBorrow{rights: rights, providers: providers}
	model := content.Manifest{ID: borrowRelayFixtureModel, Store: "fixture-store", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{{Role: "weights", Digest: "sha256:" + strings.Repeat("c", 64), Evidence: content.EvidenceHashed, Locator: "model.gguf"}}}
	designated := []storageservice.DesignatedSource{{Program: inventory, Stores: []string{model.Store}}}
	observation := storageservice.ComposedInventory{
		Stores:    []content.Store{{Name: model.Store, Placement: content.PlacementLocal}},
		Manifests: []content.ManifestHolders{{Manifest: model}},
	}
	registryChanged := make(chan struct{})
	generation := inventoryGeneration{registry: registryChanged}
	if err := borrow.observe(ctx, observation, designated, generation); err != nil {
		t.Fatal(err)
	}
	options.RightsEnforcer = borrow.enforcer(options.RightsEnforcer)

	runtime, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	if startupErrors := runtime.StartupErrors(); len(startupErrors) != 0 {
		runtime.Close()
		t.Fatalf("fixture runtime startup: %v", startupErrors)
	}
	serve, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- runtime.Serve(serve) }()
	t.Cleanup(func() {
		stop()
		if err := awaitStopped(t, done, "Borrow relay fixture"); err != nil {
			t.Error(err)
		}
	})

	env := append(providerEnvironment(flags, options), borrowRelayFixtureProgram+"="+borrower)
	current, checkCurrent := startBorrowRelayFixtureChild(t, ctx, program, env,
		func() { close(registryChanged) }, "permitted", "forbidden")
	lender.mu.Lock()
	lender.child = current
	lender.mu.Unlock()

	// The first child remains live behind its gate while a second instance
	// of the very same image makes the same request.
	other, checkOther := startBorrowRelayFixtureChild(t, ctx, program, env, nil, "forbidden")
	if other.PID() == current.PID() {
		t.Fatal("live fixture children did not have distinct occurrences")
	}
	t.Run("other-live-occurrence", checkOther)

	stale, checkStale := startBorrowRelayFixtureChild(t, ctx, program, env, nil, "forbidden")
	lender.mu.Lock()
	// Keep the real caller's PID but supply a stale creation time only in the
	// test's supervisor reading. The native peer evidence still comes from OS.
	lender.child = activationFixtureChild{occurrence: identity.Process{
		PID: stale.PID(), StartTime: stale.StartTime().Add(-time.Second),
	}}
	lender.mu.Unlock()
	t.Run("stale-creation-time", checkStale)

	lender.mu.Lock()
	lender.child = current
	lender.mu.Unlock()
	t.Run("same-occurrence-before-and-after-invalidation", checkCurrent)

	installed := slices.Clone(borrow.installed)
	staleModel := model
	staleModel.ID = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	staleObservation := storageservice.ComposedInventory{
		Stores:    observation.Stores,
		Manifests: []content.ManifestHolders{{Manifest: staleModel}},
	}
	if err := borrow.observe(ctx, staleObservation, designated, generation); err != nil {
		t.Fatal(err)
	}
	if borrow.models.Load() != nil || !slices.Equal(borrow.installed, installed) {
		t.Fatal("an invalidated Inventory result republished authority or installed a different model")
	}

	t.Run("captured-inventory-invalidation-during-native-proof", func(t *testing.T) {
		capturedEpoch := make(chan struct{})
		if err := borrow.observe(ctx, observation, designated, inventoryGeneration{registry: capturedEpoch}); err != nil {
			t.Fatal(err)
		}
		child, check := startBorrowRelayFixtureChild(t, ctx, program, env, nil, "forbidden")
		entered, resume := make(chan struct{}), make(chan struct{})
		lender.mu.Lock()
		lender.child = &borrowRelayProofGate{Process: child, entered: entered, resume: resume}
		lender.mu.Unlock()
		replaced := make(chan error, 1)
		go func() {
			defer close(resume)
			select {
			case <-ctx.Done():
				replaced <- ctx.Err()
				return
			case <-entered:
			}
			close(capturedEpoch)
			err := borrow.observe(ctx, observation, designated, inventoryGeneration{registry: make(chan struct{})})
			if err == nil && !borrow.models.Load().containsCurrent(residency.ResourceModel(model.ID)) {
				err = fmt.Errorf("replacement Inventory failed to retain the same current model")
			}
			replaced <- err
		}()
		check(t)
		if err := <-replaced; err != nil {
			t.Fatal(err)
		}
	})
}

// Pause the existing supervised-child occurrence check without changing its
// real PID or creation time.
type borrowRelayProofGate struct {
	*supervision.Process
	entered chan struct{}
	resume  <-chan struct{}
}

func (c *borrowRelayProofGate) StartTime() time.Time {
	close(c.entered)
	<-c.resume
	return c.Process.StartTime()
}

func startBorrowRelayFixtureChild(t *testing.T, ctx context.Context, program string, env []string, afterFirst func(), wants ...string) (*supervision.Process, func(*testing.T)) {
	t.Helper()
	in, gate, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	t.Cleanup(func() { gate.Close() })
	out, report, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	t.Cleanup(func() { out.Close() })

	log, err := os.Create(filepath.Join(t.TempDir(), "relay-child.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	// The runtime's leaf names this process to the child as its starting
	// runtime, as the provider start hands it.
	leaf, err := newProviderLeaf()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := leaf.close(); err != nil {
			t.Error(err)
		}
	})
	child, err := supervision.Start(ctx, supervision.Options{
		Executable: program,
		Args:       []string{"-test.run=^TestBorrowRuntimeRelayFixtureChild$"},
		Env: append(childEnvironment(os.Environ(), append(append([]string(nil), env...), borrowRelayFixtureOutcome+"="+strings.Join(wants, ","))),
			leaf.environment()...),
		Inherit:      leaf.inherit(),
		Stdin:        in,
		Stdout:       report,
		Stderr:       log,
		ForceTimeout: providerForceTimeout,
	})
	var job identity.TreeContains
	if err == nil {
		job = leafJob(child)
	}
	if handErr := leaf.started(job); handErr != nil {
		t.Error(handErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := child.Stop(); err != nil {
			t.Error(err)
		}
		if _, err := child.Wait(); err != nil {
			t.Error(err)
		}
	})

	return child, func(t *testing.T) {
		t.Helper()
		for i, want := range wants {
			if _, err := gate.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			ack := make(chan error, 1)
			go func() {
				var response [1]byte
				_, err := io.ReadFull(out, response[:])
				if err == nil && response[0] != 1 {
					err = fmt.Errorf("unexpected child acknowledgement %q", response[0])
				}
				ack <- err
			}()
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-ack:
				if err != nil {
					t.Fatalf("fixture child expected %s: %v", want, err)
				}
			}
			if i == 0 && afterFirst != nil {
				afterFirst()
			}
		}
		if err := gate.Close(); err != nil {
			t.Fatal(err)
		}
		exit := make(chan struct{})
		var code int
		var err error
		go func() {
			code, err = child.Wait()
			close(exit)
		}()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-exit:
		}
		if err != nil || code != 0 {
			diagnostic, readErr := os.ReadFile(log.Name())
			t.Fatalf("fixture child expected %v, exit %d: %v; output: %s (%v)", wants, code, err, diagnostic, readErr)
		}
	}
}

// The child issues a typed decision for each gate byte from its private fixture.
func TestBorrowRuntimeRelayFixtureChild(t *testing.T) {
	want := os.Getenv(borrowRelayFixtureOutcome)
	if want == "" {
		return
	}
	endpoint := os.Getenv(rightsclient.EndpointVariable)
	program := os.Getenv(rightsclient.ServerProgramVariable)
	borrower := os.Getenv(borrowRelayFixtureProgram)
	if !strings.HasPrefix(endpoint, listen.Endpoint("oa-x14-borrow-relay-")) || !filepath.IsAbs(program) ||
		!filepath.IsAbs(borrower) {
		t.Fatal("invalid relay fixture settings")
	}

	parent, err := identity.StartingRuntime()
	if err != nil {
		t.Fatalf("fixture runtime occurrence: %v", err)
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	client := rightsclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint,
		Server: &listen.ServerExpectation{Principal: principal, Program: program, Process: &parent}})
	subject := rwire.Subject{Account: account, Program: identity.CanonicalProgramPath(borrower)}
	for _, outcome := range strings.Split(want, ",") {
		if outcome != "permitted" && outcome != "forbidden" {
			t.Fatal("invalid relay fixture outcome")
		}
		var gate [1]byte
		if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil || gate[0] != 1 {
			t.Fatalf("relay fixture gate: %v", err)
		}
		result, err := client.DecideForContext(t.Context(), subject, storage.BorrowAction, residency.ResourceModel(borrowRelayFixtureModel))
		if err != nil || result.Outcome.String() != outcome {
			t.Fatalf("Borrow relay = %s, want %s: %v", result.Outcome, outcome, err)
		}
		if _, err := os.Stdout.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
}
