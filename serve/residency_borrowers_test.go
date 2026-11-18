package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
)

// residencyVariables are the residency variables of env, by name.
func residencyVariables(env []string) map[string]string {
	found := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if n := strings.ToUpper(name); n == residencyEndpointVar || n == residencyServerProgramVar {
			found[n] = value
		}
	}
	return found
}

// A child the runtime launches while it supervises a model residency
// carries the residency's endpoint and program; the residency's own child
// carries neither, and with no residency no child carries them, also when
// the runtime's own parent set them (FAC-R8).
func TestAChildLearnsTheSupervisedResidency(t *testing.T) {
	t.Setenv(residencyEndpointVar, `\\.\pipe\another-runtimes-residency`)
	t.Setenv(residencyServerProgramVar, `C:\elsewhere\residencyd.exe`)
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.setChildEnvironment(providerEnvironment(runtimeFlags{}, host.Options{ConfigEndpoint: "config"}))
	if got := residencyVariables(p.providerChildEnvironmentFor(modelHostName)); len(got) != 0 {
		t.Fatalf("with no residency a child carries %v", got)
	}

	program := filepath.Join(t.TempDir(), "residencyd.exe")
	lender := &providerSupervisor{p: p, endpoint: `\\.\pipe\this-runtimes-residency`, file: providerFile{Version: providerFileVersion,
		Declaration: providerDeclaration{Name: residencyName, Program: program, Endpoint: "residency", Transport: transportNative,
			Contracts: []string{storageLoan}, Activation: "on_demand"}}}
	p.supervisors[residencyName] = lender
	got := residencyVariables(p.providerChildEnvironmentFor(modelHostName))
	if got[residencyEndpointVar] != lender.endpoint || got[residencyServerProgramVar] != program {
		t.Fatalf("a child carries %v; wanted %s served by %s", got, lender.endpoint, program)
	}
	if got := residencyVariables(p.providerChildEnvironmentFor(residencyName)); len(got) != 0 {
		t.Fatalf("the residency's own child carries %v", got)
	}

	lender.file.Disabled = true
	if got := residencyVariables(p.providerChildEnvironmentFor(modelHostName)); len(got) != 0 {
		t.Fatalf("with a disabled residency a child carries %v", got)
	}
}

// Residency's launch line names the borrowers it lends to now, in place of
// the declared ones, and stays as declared when it would name none.
func TestResidencyLaunchLineNamesTheBorrowersNow(t *testing.T) {
	declared := []string{"serve", argBorrower, `C:\tools\modelhostd.exe`, argConfig, "stores.json"}
	got := residencyLaunchArguments(declared, []string{`C:\tools\engines\llamacpp\llamacpp-provider.exe`})
	want := []string{"serve", argConfig, "stores.json", argBorrower, `C:\tools\engines\llamacpp\llamacpp-provider.exe`}
	if !slices.Equal(got, want) {
		t.Fatalf("launch line %q, wanted %q", got, want)
	}
	if got := residencyLaunchArguments(declared, nil); !slices.Equal(got, declared) {
		t.Fatalf("with no borrower the line reads %q", got)
	}
}

// residencyTestChild is a running child that counts its stops.
type residencyTestChild struct {
	pid   int
	stops int
}

func (c *residencyTestChild) PID() int           { return c.pid }
func (c *residencyTestChild) Stop() error        { c.stops++; return nil }
func (c *residencyTestChild) Wait() (int, error) { return 0, nil }

// A residency whose borrowers changed starts again only at a moment no
// borrower runs: while one runs it keeps its loans and the new borrower
// reads by path, and once none runs it is stopped to relaunch with the new
// set.
func TestResidencyTakesNewBorrowersWhenNoBorrowerRuns(t *testing.T) {
	dir := t.TempDir()
	running, added := filepath.Join(dir, "running-provider.exe"), filepath.Join(dir, "added-provider.exe")
	if err := os.WriteFile(running, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	lenderChild := &residencyTestChild{pid: 100}
	lender := &providerSupervisor{p: p, endpoint: `\\.\pipe\residency`, child: lenderChild, lentTo: []string{running},
		file: providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: residencyName,
			Program: filepath.Join(dir, "residencyd.exe"), Arguments: []string{"serve", argBorrower, running, argBorrower, added},
			Endpoint: "residency", Transport: transportNative, Contracts: []string{storageLoan}, Activation: "on_demand"}}}
	borrowerChild := &residencyTestChild{pid: 200}
	borrower := &providerSupervisor{p: p, child: borrowerChild, file: providerFile{Version: providerFileVersion,
		Declaration: providerDeclaration{Name: "running", Program: running, Endpoint: "running", Transport: transportNative, Activation: "on_demand"}}}
	p.supervisors[residencyName], p.supervisors["running"] = lender, borrower

	p.relaunchResidencyForBorrowers()
	if lenderChild.stops != 0 {
		t.Fatal("residency stopped with its borrower set unchanged")
	}
	if err := os.WriteFile(added, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.relaunchResidencyForBorrowers()
	if lenderChild.stops != 0 {
		t.Fatal("residency stopped while a borrower runs")
	}
	borrower.mu.Lock()
	borrower.child = nil
	borrower.mu.Unlock()
	p.relaunchResidencyForBorrowers()
	if lenderChild.stops != 1 {
		t.Fatalf("residency stopped %d times once no borrower runs; wanted 1", lenderChild.stops)
	}
}

// residencyStopChild is a running child that tells each stop on stopped.
type residencyStopChild struct {
	pid     int
	stopped chan struct{}
}

func (c *residencyStopChild) PID() int           { return c.pid }
func (c *residencyStopChild) Stop() error        { c.stopped <- struct{}{}; return nil }
func (c *residencyStopChild) Wait() (int, error) { return 0, nil }

// residencyWithBorrowers is a runtime whose residency child runs, lending
// per its line to the programs named.
func residencyWithBorrowers(t *testing.T, borrowers ...string) (*runtimeProviders, *providerSupervisor, *residencyStopChild) {
	t.Helper()
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	child := &residencyStopChild{pid: 100, stopped: make(chan struct{}, 4)}
	arguments := []string{"serve"}
	for _, b := range borrowers {
		arguments = append(arguments, argBorrower, b)
	}
	lender := &providerSupervisor{p: p, endpoint: `\\.\pipe\residency`, child: child,
		file: providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: residencyName,
			Program: filepath.Join(t.TempDir(), "residencyd.exe"), Arguments: arguments,
			Endpoint: "residency", Transport: transportNative, Contracts: []string{storageLoan}, Activation: "on_demand"}}}
	p.supervisors[residencyName] = lender
	return p, lender, child
}

// awaitResidencyStop waits, within the test's deadline, for residency's
// child to be stopped.
func awaitResidencyStop(t *testing.T, child *residencyStopChild) {
	t.Helper()
	select {
	case <-child.stopped:
	case <-t.Context().Done():
		t.Fatal("residency was never stopped to take its new borrowers")
	}
}

// A residency launched while no borrower exists takes one later: once a
// borrower appears, residency starts again lending to it.
func TestResidencyLaunchedWithNoBorrowerTakesOneLater(t *testing.T) {
	added := filepath.Join(t.TempDir(), "added-provider.exe")
	p, lender, child := residencyWithBorrowers(t, added)
	lender.arguments()
	if err := os.WriteFile(added, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.relaunchResidencyForBorrowers()
	awaitResidencyStop(t, child)
}

// The end of a borrower's child is a moment residency can take its new
// borrowers: the runtime checks again then, with no other change.
func TestResidencyTakesNewBorrowersWhenABorrowerEnds(t *testing.T) {
	dir := t.TempDir()
	running, added := filepath.Join(dir, "running-provider.exe"), filepath.Join(dir, "added-provider.exe")
	for _, f := range []string{running, added} {
		if err := os.WriteFile(f, []byte("program"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, lender, child := residencyWithBorrowers(t, running, added)
	lender.lentTo = []string{running}
	borrower := &providerSupervisor{p: p, child: &residencyTestChild{pid: 200}, file: providerFile{Version: providerFileVersion,
		Declaration: providerDeclaration{Name: "running", Program: running, Endpoint: "running", Transport: transportNative, Activation: "on_demand"}}}
	p.supervisors["running"] = borrower
	p.relaunchResidencyForBorrowers()
	borrower.finishConfigChild(true)
	awaitResidencyStop(t, child)
}

// A check asked for while another runs is run after it.
func TestResidencyCheckAskedDuringACheckRuns(t *testing.T) {
	added := filepath.Join(t.TempDir(), "added-provider.exe")
	if err := os.WriteFile(added, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, lender, child := residencyWithBorrowers(t, added)
	lender.lentTo = []string{}
	p.residencyChecking.Store(true)
	p.relaunchResidencyForBorrowers()
	select {
	case <-child.stopped:
		t.Fatal("a second check ran beside the first")
	default:
	}
	p.residencyChecking.Store(false)
	if !p.residencyPending.Load() {
		t.Fatal("the check asked for during a running check was dropped")
	}
}

// A package provider never waits on a residency whose launch the saved-image
// check holds: it launches and reads its model by path.
func TestAPackageDoesNotWaitOnAHeldResidency(t *testing.T) {
	p, lender, _ := residencyWithBorrowers(t)
	lender.child = nil
	lender.started, lender.readiness, lender.why = true, fwire.DeclarationReadinessIdle, ""
	if !p.lenderStarting("residency") {
		t.Fatal("a residency at its first reading does not read as starting")
	}
	lender.imageWhy, lender.imageActivationWait = programUnverifiedReason, true
	if p.lenderStarting("residency") {
		t.Fatal("a package waits on a residency whose launch is held")
	}
}

// TestPackageBorrowsFollowStanding: every enabled package engine the runtime
// starts borrows, whoever published it. A package that waits for the
// person's Keep borrows nothing until the Keep, a turned-off one borrows
// nothing, and a remote declaration never borrows.
func TestPackageBorrowsFollowStanding(t *testing.T) {
	dir := t.TempDir()
	p, _, _ := residencyWithBorrowers(t)
	add := func(name string, edit func(*providerFile)) string {
		program := filepath.Join(dir, name, name+"-provider.exe")
		f := providerFile{Version: providerFileVersion, PackageRoot: filepath.Join(dir, name), Declaration: providerDeclaration{Name: name,
			Program: program, Endpoint: name, Transport: transportNative, Activation: "on_demand"}}
		if edit != nil {
			edit(&f)
		}
		p.supervisors[name] = &providerSupervisor{p: p, file: f}
		return program
	}
	other := add("other-publisher", nil)
	kept := add("awaits-keep", nil)
	add("turned-off", func(f *providerFile) { f.Disabled = true })
	add("remote", func(f *providerFile) { f.Declaration.Transport = transportRemote })
	awaiting := map[string]string{"awaits-keep": kept}
	p.awaitingMaker.Store(&awaiting)

	engines, _ := p.shippedEngines()
	if !slices.Equal(engines, []string{other}) {
		t.Fatalf("borrowers %q, wanted only the package of another publisher %q", engines, other)
	}
	// The person's Keep admits the package and its loans.
	p.awaitingMaker.Store(&map[string]string{})
	engines, _ = p.shippedEngines()
	want := []string{kept, other}
	slices.Sort(want)
	if !slices.Equal(engines, want) {
		t.Fatalf("borrowers after the Keep %q, wanted %q", engines, want)
	}
}

// A package whose program changed waits for the person's look before it
// starts, and a staged successor serves nothing yet: neither borrows.
func TestAHeldOrStagedPackageBorrowsNothing(t *testing.T) {
	dir := t.TempDir()
	p, _, _ := residencyWithBorrowers(t)
	add := func(name string) *providerSupervisor {
		f := providerFile{Version: providerFileVersion, PackageRoot: filepath.Join(dir, name), Declaration: providerDeclaration{Name: name,
			Program: filepath.Join(dir, name, name+"-provider.exe"), Endpoint: name, Transport: transportNative, Activation: "on_demand"}}
		s := &providerSupervisor{p: p, file: f}
		p.supervisors[name] = s
		return s
	}
	add("held").imageWhy = programUnverifiedReason
	staged := add("staged")
	p.retiring = map[string]*providerSupervisor{"staged": staged}
	engines, _ := p.shippedEngines()
	if len(engines) != 0 {
		t.Fatalf("borrowers %q, wanted none", engines)
	}
}

// Residency reads the store configurations the shipped inventory sources
// read, so a model the inventory lists from a configured folder resolves.
func TestResidencyReadsTheInventorysStoreConfigs(t *testing.T) {
	line := []string{"serve", argConfig, "a.json"}
	got := residencyWithConfigs(line, []string{"a.json", "b.json"})
	want := []string{"serve", argConfig, "a.json", argConfig, "b.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("launch line %q, wanted %q", got, want)
	}
}
