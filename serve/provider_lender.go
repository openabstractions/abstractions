package main

import (
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A borrower's launch waits for its lender (ruling BB section 5): the model
// host whose serve line names --residency borrows each model from residencyd,
// which the runtime starts as soon as it serves (FAC-R8; KIT-MR15). A model
// host launched while residencyd is still starting would find no lender and
// load every model from its file. The borrower's launch waits by the
// providers' change event until the lender has read ready or has settled
// otherwise: refused, not ready, unreachable, restarting after an exit, or
// never started. Only the lender's starting holds the borrower back, and
// the borrower's own caller keeps its deadline while it waits (FAC-R8).

// lenderOf is the endpoint the serve line's --residency names, "" for none.
func lenderOf(arguments []string) string {
	i := slices.Index(arguments, argResidency)
	if i < 0 || i+1 >= len(arguments) {
		return ""
	}
	return arguments[i+1]
}

// lenderStarting reports whether the loan@1 lender declared on endpoint is
// still starting: started, with no unavailable reason, and idle before its
// launch or starting.
func (p *runtimeProviders) lenderStarting(endpoint string) bool {
	p.mu.Lock()
	var lender *providerSupervisor
	for _, s := range p.supervisors {
		if s.file.Declaration.Endpoint == endpoint && slices.Contains(s.file.Declaration.Contracts, storageLoan) {
			lender = s
		}
	}
	p.mu.Unlock()
	if lender == nil || lender.unavailableReason() != "" {
		return false
	}
	lender.mu.Lock()
	defer lender.mu.Unlock()
	if lender.imageWhy != "" || lender.imageActivationWait {
		return false
	}
	return lender.started && (lender.readiness == wire.DeclarationReadinessStarting ||
		lender.readiness == wire.DeclarationReadinessIdle && lender.why != "stopped")
}

// awaitLender holds s's launch while its lender is starting. It reports
// false when supervision stopped meanwhile.
func (s *providerSupervisor) awaitLender() bool {
	endpoint := lenderOf(s.file.Declaration.Arguments)
	if endpoint == "" {
		endpoint = s.p.awaitedLender(s.file.Declaration)
	}
	if endpoint == "" {
		return true
	}
	for {
		s.p.mu.Lock()
		changes := s.p.changes
		s.p.mu.Unlock()
		if !s.p.lenderStarting(endpoint) {
			return true
		}
		select {
		case <-changes:
		case <-s.stop:
			return false
		}
	}
}
