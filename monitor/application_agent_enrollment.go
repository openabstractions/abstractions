package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

type panelAgentEnrollment interface {
	ReadAgentEnrollment(context.Context, string) (applications.AgentEnrollmentResult, error)
	SetAgentEnrollment(context.Context, applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error)
}
type nativePanelAgentEnrollment struct{ transport listen.FrameClient }

func (n nativePanelAgentEnrollment) ReadAgentEnrollment(ctx context.Context, name string) (applications.AgentEnrollmentResult, error) {
	return applications.NewApplicationsClient(n.transport.WithContext(ctx)).ReadAgentEnrollment(name)
}
func (n nativePanelAgentEnrollment) SetAgentEnrollment(ctx context.Context, r applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	return applications.NewApplicationsClient(n.transport.WithContext(ctx)).SetAgentEnrollment(r)
}
func (p *servicePanel) agentEnrollmentForPanel(ctx context.Context) (panelAgentEnrollment, error) {
	// Existing scoped fixture dependency; production uses actual @3 resolution.
	if apps, err := p.setupApplicationsForPanel(ctx); err == nil {
		if f, ok := apps.(panelAgentEnrollment); ok {
			return f, nil
		}
	}
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return nativePanelAgentEnrollment{transport: binding.Transport()}, nil
}

// appIsAgent is whether a registered name is an agent app: one of
// OpenAbstractions' own agent connectors, with or without its digest part;
// the vendor agent a catalogue entry names and only the operator path
// registers; an app whose kept Panel manifest panel declares an agent section; or an
// app whose ReadAgentEnrollment answers pending or enrolled. enrollment
// reads that answer and is called only when the others do not decide; it
// answers nil when the read failed.
func appIsAgent(name string, panel *registrationwire.PanelManifest, enrollment func() *applications.AgentEnrollment) bool {
	for _, base := range integrations.Helpers() {
		if name == base || strings.HasPrefix(name, base+"-") {
			return true
		}
	}
	// A vendor program registered under an entry's name carries no manifest
	// of OA's. The operator path registers it with the person's Keep. A
	// desktop app that registers itself counts only once it is enrolled.
	if e, ok := integrations.Named(name); ok && e.Application != "" && !e.SelfRegisters {
		return true
	}
	if panelDeclaresAgent(panel) {
		return true
	}
	if enrollment == nil {
		return false
	}
	v := enrollment()
	return v != nil && (v.State == applications.AgentEnrollmentStatePending || v.State == applications.AgentEnrollmentStateEnrolled)
}

// panelDeclaresAgent reports a kept Panel manifest's agent section.
func panelDeclaresAgent(panel *registrationwire.PanelManifest) bool {
	return panel != nil && panel.Panel != nil && slices.ContainsFunc(panel.Panel.Sections, func(s registrationwire.PanelSection) bool {
		return s.Kind == registrationwire.PanelSectionKindAgent
	})
}

// appEnrollmentReader reads name's assistant enrollment once, on its first
// call, through the Panel's applications@3 client. A failed read answers nil
// and writes one log line.
func (p *servicePanel) appEnrollmentReader(ctx context.Context, name string) func() *applications.AgentEnrollment {
	var once sync.Once
	var v *applications.AgentEnrollment
	return func() *applications.AgentEnrollment {
		once.Do(func() {
			client, err := p.agentEnrollmentForPanel(ctx)
			if err != nil {
				slog.Warn("the assistant enrollment of {app} is unreadable: {cause}", "component", "app page", "app", name, "cause", err)
				return
			}
			r, err := client.ReadAgentEnrollment(ctx, name)
			switch {
			case err != nil:
				slog.Warn("the assistant enrollment of {app} is unreadable: {cause}", "component", "app page", "app", name, "cause", err)
			case r.Outcome != applications.OutcomePage && r.Outcome != applications.OutcomeApplied || r.Enrollment == nil:
				slog.Info("the assistant enrollment of {app} reads {outcome} {reason}", "component", "app page", "app", name, "outcome", r.Outcome, "reason", r.Reason)
			default:
				v = r.Enrollment
			}
		})
		return v
	}
}
