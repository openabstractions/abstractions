package main

import (
	"context"
	"strings"

	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// integrationUpdateReason starts the reason of a call whose provider comes
// with an installed integration that waits for its update.
const integrationUpdateReason = "integration_update:"

// pendingIntegrationApps names the apps whose installed integration waits for
// its update and brings a contract serves accepts. A helper an earlier core
// placed in this account counts as its integration installed while its agent
// enrollment names it. Tests replace it.
var pendingIntegrationApps = func(ctx context.Context, enrolled releases.EnrolledFunc, serves func(string) bool) []string {
	core, table := releases.Table()
	if core == "" || len(table) == 0 {
		return nil
	}
	return releases.WaitingFor(table, core, serves, releases.InstalledOrPlaced(ctx, table, releases.Installed, releases.PlacedEnrolled(enrolled)))
}

// awaitIntegration is asked when no host serves an inference profile. With
// no pending integration that brings any version of the profile's contract
// it answers at once. Otherwise it waits for the next provider change and
// asks for another selection, and at the caller's deadline it names the
// first such app. A router renewal since the selection read its hosts ends
// the wait as a provider change does. A selection that may not wait names it
// at once.
func (p *runtimeProviders) awaitIntegration(ctx context.Context, profile string, renewed <-chan struct{}) (bool, string) {
	if p == nil || profile == "" || strings.ContainsAny(profile, "/@") {
		return false, ""
	}
	prefix := "abstraction.inference/" + profile + "@"
	apps := pendingIntegrationApps(ctx, p.agentEnrollment, func(contract string) bool { return strings.HasPrefix(contract, prefix) })
	if len(apps) == 0 {
		return false, ""
	}
	if !inference.IntegrationWaitAllowed(ctx) {
		return false, integrationUpdateReason + apps[0]
	}
	p.mu.Lock()
	changes := p.changes
	p.mu.Unlock()
	select {
	case <-renewed:
		return true, ""
	case <-changes:
		return true, ""
	case <-ctx.Done():
		return false, integrationUpdateReason + apps[0]
	}
}
