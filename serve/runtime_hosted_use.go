package main

import (
	"context"
	"strings"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/remote"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// A hosted model server spends the account its declaration names. The
// person's one decision about a program and that account (the first-spend
// question, P-M9 and architect ruling C, 2026-11-08) is
// abstraction.credentials/apply on the declared credential. A selected host
// needs its own complete decision. Credential fallback is for an absent name.

// hostedServerCredential names the credential the hosted model server host
// declares, or "" for a local server, a remote runtime (which applies its own
// credential) or an unknown name.
func (c *runtimeCredentials) hostedServerCredential(host string) string {
	if c == nil || c.hostedCredential == nil {
		return ""
	}
	return c.hostedCredential(host)
}

// hostedUseCredential is the declared credential that decides complete on
// resource for s on this machine, or "" when the ordinary decision applies:
// another action, a local server, a remote peer's call or a remote program.
func (c *runtimeCredentials) hostedUseCredential(ctx context.Context, s inference.Subject, action, resource string) string {
	if action != inference.ActionComplete {
		return ""
	}
	if _, incoming := ctx.Value(incomingRemoteKey{}).(incomingRemoteCall); incoming || remote.ValidSubjectProgram(s.Program) {
		return ""
	}
	host, ok := strings.CutPrefix(resource, "host:")
	if !ok || host == "" {
		return ""
	}
	return c.hostedServerCredential(host)
}

// decideHostedUse first decides complete on the requested host. The old
// credential fallback applies only to a name proved absent throughout that
// decision and the following credential read.
func (c *runtimeCredentials) decideHostedUse(ctx context.Context, bound rwire.Subject, resource, credential string, ask bool) rwire.DecisionOutcome {
	host, _ := strings.CutPrefix(resource, "host:")
	_, selected := enforce.ExpectedHostBinding(ctx, host)
	var publication *hostBindingPublication
	if c.hostBindings != nil {
		publication = c.hostBindings.current.Load()
		if publication != nil && publication.held && !publication.view[host].serving {
			return rwire.DecisionOutcomeUnavailable
		}
	}
	own := c.runtimeRights.decide(ctx, bound, inference.ActionComplete, resource).Outcome
	if own != rwire.DecisionOutcomeNotGranted || selected {
		return own
	}
	if !publication.hostRightsReady() || c.hostBindings.current.Load() != publication {
		return rwire.DecisionOutcomeUnavailable
	}
	if publication.view[host].serving {
		if ask {
			inference.AskedFrom(ctx).Add(c.askFirstUse(ctx, bound, boundPeer(ctx, bound), inference.ActionComplete, resource))
		}
		return own
	}
	account := credentials.ResourceFor(credential)
	use := c.useDecision(ctx, bound, account)
	if ctx.Err() != nil || c.hostBindings.current.Load() != publication {
		return rwire.DecisionOutcomeUnavailable
	}
	if use == rwire.DecisionOutcomeNotGranted && ask && c.firstUse != nil {
		inference.AskedFrom(ctx).Add(c.firstUse(ctx, bound, requesterPublisher(boundPeer(ctx, bound)), credentials.ActionApply, account))
	}
	return use
}

// hostedStanding is the router's HostedStandingReader: the quiet decision of
// complete on hosted server host for the caller ctx carries, read before the
// router picks among several hosted servers. A caller already allowed on one
// account is routed there and asked nothing about another; a server whose
// decision is a deny comes last. A caller ctx binds no peer for, a remote
// peer's call and a remote program keep the ordinary order.
func (c *runtimeCredentials) hostedStanding(ctx context.Context, host string) router.HostedStanding {
	if c == nil || c.runtimeRights == nil {
		return router.HostedUndecided
	}
	peer := inference.PeerFromContext(ctx)
	if peer == nil {
		return router.HostedUndecided
	}
	bindSubject := inferenceservice.SubjectFromPeer
	if peer.Transport == identity.TransportLoopback {
		bindSubject = gateway.LoopbackSubject
	}
	s, err := bindSubject(peer)
	if err != nil || s.Account == "" || s.Program == "" {
		return router.HostedUndecided
	}
	return c.hostedStandingOf(ctx, s, host)
}

// hostedStandingOf is hostedStanding for the bound subject s.
func (c *runtimeCredentials) hostedStandingOf(ctx context.Context, s inference.Subject, host string) router.HostedStanding {
	resource := inference.ResourceHost(host)
	credential := c.hostedUseCredential(ctx, s, inference.ActionComplete, resource)
	if credential == "" {
		return router.HostedUndecided
	}
	switch c.decideHostedUse(ctx, rwire.Subject{Account: s.Account, Program: s.Program}, resource, credential, false) {
	case rwire.DecisionOutcomePermitted:
		return router.HostedPermitted
	case rwire.DecisionOutcomeNotGranted:
		return router.HostedUndecided
	default:
		return router.HostedRefused
	}
}

// decideInference is inference.Config.Decide. Selected hosts use their
// exact complete decision. A name-only hosted request can use the credential
// fallback after the serving view proves that name absent.
func (c *runtimeCredentials) decideInference(ctx context.Context, s inference.Subject, action, resource string) (string, error) {
	if host, ok := strings.CutPrefix(resource, "host:"); ok && action == inference.ActionComplete {
		if _, selected := enforce.ExpectedHostBinding(ctx, host); selected {
			return c.runtimeRights.decideInference(ctx, s, action, resource)
		}
	}
	if credential := c.hostedUseCredential(ctx, s, action, resource); credential != "" {
		bound := rwire.Subject{Account: s.Account, Program: s.Program}
		return c.decideHostedUse(ctx, bound, resource, credential, !inference.PreloadAdmission(ctx)).String(), nil
	}
	return c.runtimeRights.decideInference(ctx, s, action, resource)
}
