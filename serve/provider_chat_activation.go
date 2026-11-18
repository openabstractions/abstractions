package main

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

type nativeChatActivationFailure string

func (failure nativeChatActivationFailure) Error() string { return string(failure) }
func (failure nativeChatActivationFailure) ChatActivationFailure() string {
	return string(failure)
}

// nativeChatActivation retains one runtime supervisor and its launch generation.
// Capturing it leaves the supervisor's activation state and child untouched.
type nativeChatActivation struct {
	providers  *runtimeProviders
	supervisor *providerSupervisor
	name       string
	binding    string
	generation uint64
	used       atomic.Bool
	ready      atomic.Pointer[identity.Process]
}

func (p *runtimeProviders) offerChatActivation(ctx context.Context, action string) {
	if action != inference.ActionComplete {
		return
	}
	if offer, ok := ctx.(interface {
		OfferChatActivation(func(context.Context, *router.Host) (func(context.Context) error, func(context.Context) (identity.Process, error)))
	}); ok {
		offer.OfferChatActivation(p.offerNativeChatActivation)
	}
}

func (p *runtimeProviders) offerNativeChatActivation(ctx context.Context, selected *router.Host) (func(context.Context) error, func(context.Context) (identity.Process, error)) {
	if p == nil || selected == nil || selected.Wire != router.WireNative || ctx.Err() != nil {
		return nil, nil
	}
	binding, known := enforce.ExpectedHostBinding(ctx, selected.Name)
	if !known || binding == "" || binding != selected.BindingID {
		return nil, nil
	}
	p.mu.Lock()
	if p.closingLocked() || p.retiring[selected.Name] != nil {
		p.mu.Unlock()
		return nil, nil
	}
	s := p.supervisors[selected.Name]
	p.mu.Unlock()
	if s == nil || s.file.bindingID() != binding || !checksSavedProviderImage(s.file) {
		return nil, nil
	}
	d := s.file.Declaration
	if d.Activation != fwire.ActivationOnDemand.String() {
		return nil, nil
	}
	// An installed ModelHost serves Chat@3 on its designated leaf even when
	// its saved declaration names the older chat profile.
	if !slices.Contains(d.Contracts, inference.ChatV3Contract) && (d.Name != modelHostName || !p.shippedProgram(s.file)) {
		return nil, nil
	}
	s.mu.Lock()
	generation := s.activationGeneration
	s.mu.Unlock()
	activation := &nativeChatActivation{providers: p, supervisor: s, name: selected.Name, binding: binding, generation: generation}
	return activation.wait, activation.recheck
}

func (a *nativeChatActivation) current(ctx context.Context) (*providerSupervisor, string) {
	if ctx.Err() != nil {
		return nil, "caller"
	}
	p := a.providers
	p.mu.Lock()
	s := p.supervisors[a.name]
	current := !p.closingLocked() && p.retiring[a.name] == nil && s == a.supervisor &&
		s.file.bindingID() == a.binding && p.registrationBindingCurrentLockedContext(hostSurveyRegistryContext(ctx), a.name, a.binding)
	p.mu.Unlock()
	if ctx.Err() != nil {
		return nil, "caller"
	}
	if !current {
		return nil, "invalid"
	}
	return s, ""
}

func (s *providerSupervisor) activatePrepared(ctx context.Context, generation uint64, activation *providerActivation) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return "caller"
	}
	select {
	case <-s.stop:
		return "provider:closed"
	default:
	}
	if activation != s.activation || generation != s.activationGeneration {
		if activation != nil && activation.failure != "" {
			return activation.failure
		}
		return "invalid"
	}
	s.wantedOnce.Do(func() { close(s.wanted) })
	retry := s.imageActivationWait && s.imageWhy == "" && !s.missing
	if s.takeStoppedRetryLocked() || retry {
		select {
		case s.retry <- struct{}{}:
		default:
		}
	}
	return ""
}

func (a *nativeChatActivation) wait(ctx context.Context) error {
	if !a.used.CompareAndSwap(false, true) {
		return nativeChatActivationFailure("invalid")
	}
	s, why := a.current(ctx)
	if why != "" {
		return nativeChatActivationFailure(why)
	}
	if why := s.checkRouteImage(ctx); why != "" {
		return nativeChatActivationFailure(why)
	}
	if _, why = a.providers.awaitProviderActivation(ctx, func() (*providerSupervisor, string) {
		return a.current(ctx)
	}, &a.generation, func() {
		inference.ReportExecutionProgress(ctx, string(iwire.ChatProgressPhaseActivating))
	}); why != "" {
		return nativeChatActivationFailure(why)
	}
	process, err := a.currentProcess(ctx)
	if err != nil {
		return err
	}
	a.ready.Store(&process)
	return nil
}

func (a *nativeChatActivation) currentProcess(ctx context.Context) (identity.Process, error) {
	s, why := a.current(ctx)
	if why != "" {
		return identity.Process{}, nativeChatActivationFailure(why)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.stop:
		return identity.Process{}, nativeChatActivationFailure("provider:closed")
	default:
	}
	if s.activationGeneration != a.generation || s.readiness != fwire.DeclarationReadinessReady || s.childExitErr != nil || s.missing {
		return identity.Process{}, nativeChatActivationFailure("invalid")
	}
	var process identity.Process
	switch child := s.child.(type) {
	case interface{ Process() identity.Process }:
		process = child.Process()
	case interface {
		PID() int
		StartTime() time.Time
	}:
		process = identity.Process{PID: child.PID(), StartTime: child.StartTime()}
	}
	if process.PID <= 0 || process.StartTime.IsZero() && process.Generation == 0 {
		return identity.Process{}, nativeChatActivationFailure(programUnverifiedReason)
	}
	return process, nil
}

func (a *nativeChatActivation) recheck(ctx context.Context) (identity.Process, error) {
	want := a.ready.Load()
	if want == nil {
		return identity.Process{}, nativeChatActivationFailure("invalid")
	}
	process, err := a.currentProcess(ctx)
	if err != nil {
		return identity.Process{}, err
	}
	if process.PID != want.PID || !process.StartTime.Equal(want.StartTime) || process.Generation != want.Generation {
		return identity.Process{}, nativeChatActivationFailure("invalid")
	}
	if why := a.supervisor.checkRouteImage(ctx); why != "" {
		return identity.Process{}, nativeChatActivationFailure(why)
	}
	process, err = a.currentProcess(ctx)
	if err != nil {
		return identity.Process{}, err
	}
	if process.PID != want.PID || !process.StartTime.Equal(want.StartTime) || process.Generation != want.Generation {
		return identity.Process{}, nativeChatActivationFailure("invalid")
	}
	return process, nil
}
