package main

import (
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"slices"

	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// residencyEndpointVar and residencyServerProgramVar name, to every child
// the runtime launches while it supervises a model residency, that
// residency's endpoint and the program the runtime started there (facade
// FAC-R8). A provider binds the endpoint only to that program under its own
// account.
const (
	residencyEndpointVar      = "ABSTRACTION_RESIDENCY_ENDPOINT"
	residencyServerProgramVar = "ABSTRACTION_RESIDENCY_SERVER_PROGRAM"
)

// shippedEngines are the programs that borrow, and the programs of the
// shipped inventory sources: the one rule that decides both the Borrow rules
// (runtimeBorrow.observe) and the programs residency lends to
// (residencyLaunchArguments). A borrower is a local engine the runtime
// starts: the model host with product standing, and every enabled package
// declaration the runtime admitted, whatever its publisher, a package the
// person kept included. A declaration that waits for the person's Keep or
// for the person's look at a changed program, a staged successor, a
// turned-off one and a remote one borrow nothing.
func (p *runtimeProviders) shippedEngines() ([]string, []string) {
	var programs, sources []string
	for _, s := range p.servingSupervisors() {
		s.mu.Lock()
		held := s.imageWhy != ""
		s.mu.Unlock()
		if held {
			continue
		}
		f := s.file
		d := f.Declaration
		if d.remote() || d.host() || f.Disabled {
			continue
		}
		if slices.Contains(d.Contracts, storageInventorySource) && p.shippedProvider(f) {
			sources = append(sources, d.Program)
		}
		if p.startsEngine(f) {
			programs = append(programs, d.Program)
		}
	}
	slices.Sort(programs)
	return slices.Compact(programs), sources
}

// startsEngine reports an enabled local declaration the runtime starts as an
// engine: the model host with product standing, or a package declaration
// with standing or the person's Keep that waits for nothing.
func (p *runtimeProviders) startsEngine(f providerFile) bool {
	d := f.Declaration
	if d.remote() || d.host() || f.Disabled || f.unbound != "" || d.Program == "" {
		return false
	}
	if d.Name == modelHostName && p.shippedProvider(f) {
		return true
	}
	return f.PackageRoot != "" && !p.awaitsMakerKeep(f)
}

// residencyBorrowersNow are the programs residency lends to at this launch:
// the borrowers its declared line names whose file still exists, then every
// shipped engine (shippedEngines).
func (p *runtimeProviders) residencyBorrowersNow(declared []string) []string {
	var borrowers []string
	add := func(program string) {
		if !slices.ContainsFunc(borrowers, func(b string) bool { return oasetup.SamePrograms(b, program) }) {
			borrowers = append(borrowers, program)
		}
	}
	for i := 0; i+1 < len(declared); i++ {
		if declared[i] != argBorrower {
			continue
		}
		if info, err := os.Lstat(declared[i+1]); err == nil && info.Mode().IsRegular() {
			add(declared[i+1])
		}
	}
	engines, _ := p.shippedEngines()
	for _, program := range engines {
		add(program)
	}
	return borrowers
}

// residencySourceConfigs are the store configurations the shipped
// inventory sources read (their --config words), so residency resolves a
// model the inventory lists with the same stores.
func (p *runtimeProviders) residencySourceConfigs() []string {
	var configs []string
	for _, s := range p.sorted() {
		f := s.file
		d := f.Declaration
		if f.Disabled || d.remote() || d.host() || !slices.Contains(d.Contracts, storageInventorySource) || !p.shippedProvider(f) {
			continue
		}
		for i := 0; i+1 < len(d.Arguments); i++ {
			if d.Arguments[i] == argConfig && !slices.Contains(configs, d.Arguments[i+1]) {
				configs = append(configs, d.Arguments[i+1])
			}
		}
	}
	return configs
}

// residencyWithConfigs is residency's serve line with each of configs it
// does not name yet added as a --config word.
func residencyWithConfigs(arguments, configs []string) []string {
	out := slices.Clone(arguments)
	for _, config := range configs {
		named := false
		for i := 0; i+1 < len(out); i++ {
			if out[i] == argConfig && out[i+1] == config {
				named = true
			}
		}
		if !named {
			out = append(out, argConfig, config)
		}
	}
	return out
}

// residencyLaunchArguments is residency's serve line with its borrowers
// replaced by borrowers. A line with no borrower left stays as declared.
func residencyLaunchArguments(arguments, borrowers []string) []string {
	if len(borrowers) == 0 {
		return arguments
	}
	out := make([]string, 0, len(arguments)+2*len(borrowers))
	for i := 0; i < len(arguments); i++ {
		if arguments[i] == argBorrower && i+1 < len(arguments) {
			i++
			continue
		}
		out = append(out, arguments[i])
	}
	for _, b := range borrowers {
		out = append(out, argBorrower, b)
	}
	return out
}

// residencySupervisor is the supervisor of the runtime's model residency,
// nil when none is declared, it is disabled or it cannot run.
func (p *runtimeProviders) residencySupervisor() *providerSupervisor {
	p.mu.Lock()
	s := p.supervisors[residencyName]
	p.mu.Unlock()
	if s == nil || s.file.Disabled || s.unavailableReason() != "" || len(s.file.Declaration.lenderHolds()) == 0 {
		return nil
	}
	return s
}

// awaitedLender is the declared endpoint of the residency whose start an
// installed package provider launching from d waits for, "" for none: d's
// package lists a part that takes a loan other than a path, and the runtime
// supervises a residency.
func (p *runtimeProviders) awaitedLender(d providerDeclaration) string {
	if !p.installedPackageProvider(d) {
		return ""
	}
	lender := p.residencySupervisor()
	if lender == nil {
		return ""
	}
	pkg, ok := p.installedPackageOf(d.Program)
	if !ok || !packageTakesLoans(pkg.PackageRoot) {
		return ""
	}
	return lender.file.Declaration.Endpoint
}

// packageTakesLoans reports a package root whose oa-engine.json lists a
// part that takes a loan other than a path.
func packageTakesLoans(root string) bool {
	if root == "" {
		return false
	}
	m, err := readRootManifest(root)
	if err != nil {
		return false
	}
	for _, part := range m.Parts {
		if slices.ContainsFunc(part.Loans, func(k engine.LoanKind) bool { return k != engine.LoanKindPath }) {
			return true
		}
	}
	return false
}

// relaunchResidencyForBorrowers stops the running residency when the
// borrowers it would launch with now differ from the ones it runs with and
// no borrower's process runs: residency then starts again with the new set
// and no loan in use ends. While a borrower runs, the check waits for the
// next change; a provider launched meanwhile reads its model by path.
func (p *runtimeProviders) relaunchResidencyForBorrowers() {
	// A check asked for while one runs makes the running one check again.
	p.residencyPending.Store(true)
	for p.residencyChecking.CompareAndSwap(false, true) {
		p.residencyPending.Store(false)
		p.checkResidencyBorrowers()
		p.residencyChecking.Store(false)
		if !p.residencyPending.Load() {
			return
		}
	}
}

// checkResidencyBorrowers is one borrower-set check
// (relaunchResidencyForBorrowers).
func (p *runtimeProviders) checkResidencyBorrowers() {
	s := p.residencySupervisor()
	if s == nil {
		return
	}
	s.mu.Lock()
	child, running := s.child, s.lentTo
	s.mu.Unlock()
	if child == nil || running == nil {
		return
	}
	next := p.residencyBorrowersNow(s.file.Declaration.Arguments)
	if len(next) == 0 || slices.EqualFunc(next, running, oasetup.SamePrograms) {
		return
	}
	for _, program := range running {
		if p.borrowerRunning(program) {
			return
		}
	}
	for _, program := range next {
		if p.borrowerRunning(program) {
			return
		}
	}
	if p.report != nil {
		p.report(fmt.Errorf("provider %s starts again: the programs it lends to changed", residencyName))
	}
	s.mu.Lock()
	s.relaunching = true
	s.mu.Unlock()
	//unchecked: the supervisor's own wait sees the exit and relaunches at once
	_ = child.Stop()
}

// borrowerRunning reports a supervised child running program.
func (p *runtimeProviders) borrowerRunning(program string) bool {
	for _, s := range p.sorted() {
		if s.file.Declaration.Name == residencyName || !oasetup.SamePrograms(s.file.Declaration.Program, program) {
			continue
		}
		if s.pid() != 0 {
			return true
		}
	}
	return false
}
