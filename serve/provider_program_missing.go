package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// programMissingReason is the reading of a local provider declaration whose
// program image is gone (architect ruling 2026-11-09, item 4): the router and
// the resolver skip it, and the declaration stays registered until the
// person or Setup withdraws it. A stale declaration from a deleted dev
// worktree otherwise kept its models routed to a program
// that cannot start.
const programMissingReason = "program:missing"

// programImageMissing reports whether a declared program path names no file.
// Only an absolute path is read; any error other than not-exist leaves the
// declaration as it was, so an unreadable folder does not withdraw a provider.
func programImageMissing(program string) bool {
	if program == "" || !filepath.IsAbs(program) {
		return false
	}
	_, err := os.Stat(program)
	return errors.Is(err, fs.ErrNotExist)
}

// recheckProgram reads whether the supervisor's local program image exists
// and records it. It reports whether the reading changed; the caller tells
// the watchers. A remote runtime, a host, and a declaration this platform
// cannot run (unavailableReason) are not read.
func (s *providerSupervisor) recheckProgram() bool {
	d := s.file.Declaration
	if d.remote() || d.host() || s.unavailableReason() != "" {
		return false
	}
	missing := programImageMissing(d.Program)
	s.mu.Lock()
	changed := s.missing != missing
	if changed && s.child == nil && checksSavedProviderImage(s.file) {
		// A return clears the presence bit and adds the proof fence in one
		// publication. Router refresh cannot observe an unchecked return.
		s.imageWhy = programUnverifiedReason
	}
	s.missing = missing
	s.mu.Unlock()
	if s.p != nil {
		s.p.logProgramPresence(d.Name, d.Program, missing)
	}
	return changed
}

// programUnavailable reports whether a local image can be offered.
func (s *providerSupervisor) programUnavailable() bool {
	return s.imageBlockReason() != ""
}

func (s *providerSupervisor) imageBlockReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.missing {
		return programMissingReason
	}
	if s.child == nil {
		return s.imageWhy
	}
	return ""
}

func (s *providerSupervisor) setImageWhy(why string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child != nil || s.imageWhy == why {
		return false
	}
	s.imageWhy = why
	return true
}

// recheckPrograms re-reads every supervised declaration's program image and
// tells the watchers once when any reading changed, so the router's host
// list and the registry listing follow a removed or restored program. It
// must be called without p.mu held.
func (p *runtimeProviders) recheckPrograms() {
	p.recheckProgramsContext(context.Background())
}

func (p *runtimeProviders) recheckProgramsContext(ctx context.Context) {
	changed := false
	review := false
	for _, s := range p.sorted() {
		if s.recheckProgram() {
			changed = true
		}
		imageChanged, needsReview := s.recheckSavedProvider(ctx)
		changed = changed || imageChanged
		review = review || needsReview
	}
	if changed {
		p.notify("provider program missing changed")
	}
	if worker := p.returnedImageReview.Load(); worker != nil && (review || len(p.returnedMissingProviders()) != 0) {
		worker.Request()
	}
}

// logProgramPresence writes one line when a declaration's program goes
// missing and one when it is back. The last reported state is kept per
// declaration name, so a replaced supervisor of the same declaration and
// repeated reconciles say nothing new.
func (p *runtimeProviders) logProgramPresence(name, program string, missing bool) {
	if missing {
		_, loaded := p.programLogged.LoadOrStore(name, true)
		if loaded && !p.programLogged.CompareAndSwap(name, false, true) {
			return
		}
		if p.report != nil {
			p.report(fmt.Errorf("provider %s: program %s is missing; the router skips it until the program is back or the declaration is withdrawn", name, program))
		}
		return
	}
	if p.programLogged.CompareAndSwap(name, true, false) && p.report != nil {
		p.report(fmt.Errorf("provider %s: program %s is back; the router offers it again", name, program))
	}
}

// programMissingHost is the router host of a declaration whose program is
// missing: its declared models stay listed, not servable, with the reason
// program:missing:<name>, so a request for one names what it waits for. The
// host is never dialed. A declaration that lists its models only live has
// nothing to list and gets no host.
func (p *runtimeProviders) programMissingHost(s *providerSupervisor) *router.Host {
	d := s.file.Declaration
	if len(d.Models) == 0 || s.endpoint == "" {
		return nil
	}
	h, err := router.NewNative(d.Name, s.endpoint, listen.ServerExpectation{Principal: p.principal, Program: d.Program}, d.Models, d.mediatedInferenceProfiles())
	if err != nil {
		return nil
	}
	h.BindingID, h.DeclaredBy = s.file.bindingID(), s.file.DeclaredBy
	reason := inference.ProgramMissingPrefix + d.Name
	h.Unavailable = func() string { return reason }
	return h
}
