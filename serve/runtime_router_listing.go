package main

import (
	"context"
	"errors"
	"slices"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// callerHostListing projects current native host-use and credential eligibility.
// The router service supplies a freshly rechecked peer after the survey. This
// path evaluates the holder in process and never reads or returns a key.
func (c *runtimeCredentials) callerHostListing(ctx context.Context, peer *identity.Peer, hosts []router.HostState) ([]router.HostState, error) {
	subject, err := inferenceservice.SubjectFromPeer(peer)
	if err != nil || c == nil || c.holder == nil || c.runtimeRights == nil || subject.Account != c.owner {
		return nil, errors.New("native host caller unavailable")
	}
	return projectCallerHosts(hosts, func(host router.HostState) router.AvailabilityCause {
		// A shared survey refusal supplies no proof of this caller's first use.
		if !host.Servable && host.AvailabilityCause != "" {
			if host.AvailabilityCause == router.AvailabilityRights {
				return router.AvailabilityOther
			}
			return host.AvailabilityCause
		}
		return c.subjectHostAvailability(ctx, subject, host, nil)
	}), nil
}

// The native listing and the guarded operator commit share one subject-taking
// eligibility owner. Prospective is private to the pinned provider pair: only
// that pair's pending apply and host-use permits are treated as granted.
func (c *runtimeCredentials) subjectHostAvailability(ctx context.Context, subject inference.Subject, host router.HostState, retained *asks.PermissionRequest) router.AvailabilityCause {
	if c == nil || c.holder == nil || c.runtimeRights == nil || subject.Account != c.owner {
		return router.AvailabilityCredential
	}
	if retained == nil {
		return c.listedHostAvailability(ctx, subject, host)
	}
	name, ok := asks.ProviderPermissionName(*retained)
	if !ok || retained.Targets[0].Account != subject.Account || !identity.SameSubjectProgram(retained.Targets[0].Program, subject.Program) || name != host.Host {
		return router.AvailabilityRights
	}
	configured, err := hostedcatalogue.Select(name)
	if err != nil || !host.Hosted || host.Base != configured.Base || host.Wire != configured.Kind || host.Credential != configured.Credential {
		return router.AvailabilityConfiguration
	}
	checked := c.holder.Check(ctx, listingCredentialUse(subject, host, router.CredentialConsumer), func(ctx context.Context, useSubject cwire.Subject, action, resource string) (string, error) {
		if action != credentials.ActionApply {
			return rwire.DecisionOutcomeUnavailable.String(), nil
		}
		if subject.Account == useSubject.Account && identity.SameSubjectProgram(subject.Program, useSubject.Program) && resource == credentials.ResourceFor(host.Credential) {
			return rwire.DecisionOutcomePermitted.String(), nil
		}
		return c.useDecision(ctx, rwire.Subject{Account: useSubject.Account, Program: useSubject.Program}, resource).String(), nil
	})
	if checked.Outcome != cwire.ApplyOutcomeApplied || checked.Revision == "" {
		return router.AvailabilityCredential
	}
	return ""
}

func listingCredentialUse(subject inference.Subject, host router.HostState, consumer string) cwire.Use {
	return cwire.Use{Subject: cwire.Subject{Account: subject.Account, Program: subject.Program}, Name: host.Credential, Consumer: consumer, Target: router.Target(host.Base)}
}

func (c *runtimeCredentials) listedHostAvailability(ctx context.Context, subject inference.Subject, host router.HostState) router.AvailabilityCause {
	refusal, err := c.standingInference(ctx, subject, host.Host, "")
	hostAsk := refusal == "rights:not_granted" && grants.FirstUseMode(inference.ActionComplete, inference.ResourceHost(host.Host)) == rwire.PermissionFirstUseExact
	if err != nil || ctx.Err() != nil || refusal != "" && !hostAsk {
		return router.AvailabilityOther
	}
	credentialAsk := false
	// A paired PC is reached under its pairing, with no credential.
	if host.Hosted && !host.Paired {
		consumer := router.CredentialConsumer
		if slices.Contains(host.Profiles, router.ProfileChat) {
			consumer = inference.Contract
		}
		decision := rwire.DecisionOutcomeUnavailable
		checked := c.holder.Check(ctx, listingCredentialUse(subject, host, consumer), func(ctx context.Context, useSubject cwire.Subject, action, resource string) (string, error) {
			if action == credentials.ActionApply && resource == credentials.ResourceFor(host.Credential) {
				decision = c.useDecision(ctx, rwire.Subject{Account: useSubject.Account, Program: useSubject.Program}, resource)
			}
			return decision.String(), nil
		})
		credentialAsk = checked.Outcome == cwire.ApplyOutcomeNotPermitted && decision == rwire.DecisionOutcomeNotGranted &&
			grants.FirstUseMode(credentials.ActionApply, credentials.ResourceFor(host.Credential)) == rwire.PermissionFirstUseExact
		if checked.Revision == "" || checked.Outcome != cwire.ApplyOutcomeApplied && !credentialAsk {
			return router.AvailabilityCredential
		}
	}
	if hostAsk || credentialAsk {
		return router.AvailabilityRights
	}
	return ""
}

func projectCallerHosts(hosts []router.HostState, check func(router.HostState) router.AvailabilityCause) []router.HostState {
	out := slices.Clone(hosts)
	for i, host := range out {
		if cause := check(host); cause != "" {
			out[i].Servable = false
			out[i].AvailabilityCause = cause
			out[i].Why = "not available to this program"
		}
	}
	return out
}

// A survey may predate a registry edit. Recheck each hosted binding against
// the current native declarations before attesting that it can serve a caller.
func projectCallerHostBindings(hosts []router.HostState, files []providerFile) []router.HostState {
	return projectCallerHosts(hosts, func(host router.HostState) router.AvailabilityCause {
		// A paired runtime has no provider file; its row tells its last
		// authenticated answer.
		if !host.Hosted || host.Paired {
			return ""
		}
		if !providerFixedBindingAvailable(host, files) {
			return router.AvailabilityConfiguration
		}
		matches := 0
		for _, file := range files {
			d := file.Declaration
			if d.Name == host.Host && !file.Disabled && d.Host != nil && d.Host.Hosted && d.Host.Base == host.Base && d.Host.Kind == host.Wire && d.Host.Credential == host.Credential {
				matches++
			}
		}
		if matches != 1 {
			return router.AvailabilityConfiguration
		}
		return ""
	})
}
