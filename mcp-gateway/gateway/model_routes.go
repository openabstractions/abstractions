package gateway

import (
	"cmp"
	"context"
	"slices"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
	wire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

func (o *OA) listModelRoutes(ctx context.Context, hosts func(context.Context, bool) (wire.HostsSnapshot, error), models []Model, families []wire.Family) {
	if len(models) == 0 {
		return
	}
	view, err := hosts(ctx, false)
	if err != nil {
		return
	}
	policy, err := o.machine.ResolveRightsAuthorization(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return
	}
	addModelRoutes(models, families, view.Hosts, func(host wire.HostState) bool {
		return canListModelRoute(host, func(action, resource string) (rights.Decision, error) {
			return policy.DecideContext(ctx, action, resource)
		})
	})
}

// Text completion routes need chat on both the listed alias and its host.
// Repeated host rows cannot prove which declaration an alias uses.
func addModelRoutes(models []Model, families []wire.Family, hosts []wire.HostState, allowed func(wire.HostState) bool) {
	hostByName := make(map[string]wire.HostState, len(hosts))
	duplicate := make(map[string]bool)
	for _, host := range hosts {
		_, seen := hostByName[host.Host]
		duplicate[host.Host] = duplicate[host.Host] || seen
		hostByName[host.Host] = host
	}
	aliases := make(map[string][]wire.Alias, len(families))
	for _, family := range families {
		aliases[family.Family] = family.Names
	}
	eligible := make(map[string]bool)
	for i := range models {
		model := &models[i]
		for _, alias := range aliases[model.Family] {
			host, known := hostByName[alias.Host]
			if !alias.Servable || !slices.Contains(model.Aliases, alias.Name) || !known || duplicate[alias.Host] || alias.Hosted != host.Hosted {
				continue
			}
			if !slices.Contains(alias.Profiles, router.ProfileChat) || !slices.Contains(host.Profiles, router.ProfileChat) {
				continue
			}
			if _, checked := eligible[alias.Host]; !checked {
				eligible[alias.Host] = allowed(host)
			}
			if !eligible[alias.Host] {
				continue
			}
			route := ModelRoute{Alias: alias.Name, Hosting: "local"}
			if host.Hosted {
				route.Hosting, route.Credential = "hosted", host.Credential
			}
			model.Routes = append(model.Routes, route)
		}
		slices.SortFunc(model.Routes, func(a, b ModelRoute) int {
			return cmp.Or(cmp.Compare(a.Alias, b.Alias), cmp.Compare(a.Hosting, b.Hosting), cmp.Compare(a.Credential, b.Credential))
		})
		model.Routes = slices.Compact(model.Routes)
	}
}

func canListModelRoute(host wire.HostState, decide func(action, resource string) (rights.Decision, error)) bool {
	if host.Host == "" || !host.Up || host.Domain != "" || host.Hosted && !credentialName(host.Credential) {
		return false
	}
	// The native owner attests that a rights-only block can raise a first-use
	// question and that any saved credential still has a live bound record.
	askable := host.AvailabilityCause != nil && *host.AvailabilityCause == wire.AvailabilityCauseRights
	if !(host.Servable && host.AvailabilityCause == nil || !host.Servable && askable) {
		return false
	}
	complete := inference.ResourceHost(host.Host)
	useHost, err := decide(inference.ActionComplete, complete)
	if err != nil || !callableModelPermission(useHost, inference.ActionComplete, complete) {
		return false
	}
	hostNeedsAsk := useHost.Outcome == rights.DecisionOutcomeNotGranted
	if !host.Hosted {
		return askable == hostNeedsAsk
	}
	credential := credentials.ResourceFor(host.Credential)
	useCredential, err := decide(credentials.ActionApply, credential)
	if err != nil || useCredential.PolicyRevision != useHost.PolicyRevision || !callableModelPermission(useCredential, credentials.ActionApply, credential) {
		return false
	}
	credentialNeedsAsk := useCredential.Outcome == rights.DecisionOutcomeNotGranted
	return askable == (hostNeedsAsk || credentialNeedsAsk)
}

// The same exact first-use catalogue that admits the native question says
// whether a missing rule can be asked for. A quiet decision raises no Ask.
func callableModelPermission(decision rights.Decision, action, resource string) bool {
	return decision.PolicyRevision != "" && (decision.Outcome == rights.DecisionOutcomePermitted ||
		enforce.PermittedOrNotGranted(decision.Outcome) && grants.FirstUseMode(action, resource) == rights.PermissionFirstUseExact)
}
