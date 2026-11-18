package main

import (
	"context"
	"log"
	"maps"
	"runtime"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// boxRetainScopeKey marks the native box subject a receiving owner verified.
type boxRetainScopeKey struct{}

// boxOwnProven is app's trusted input to the compiled box-own decision. Only
// a native listener sets the marker, after checking the held job root and
// the app's current kept image.
func boxOwnProven(app string) func(context.Context, rights.Subject) bool {
	return func(ctx context.Context, subject rights.Subject) bool {
		scope, ok := ctx.Value(boxRetainScopeKey{}).(rights.Subject)
		got, workspace, parsed := identity.ParseBoxSubject(subject.Program)
		return ok && scope == subject && subject.Account != "" && parsed && workspace != "" && got == app
	}
}

// configureBoxOwn gives each kept declaration with both a box and an agent
// section its compiled box-own default, with that app's own proof
// (RULING-2026-12-05-batch-2 7(c)). It runs once the directory has read its
// kept declarations and before revision decisions start.
func (r *runtimeRights) configureBoxOwn(ctx context.Context, d *applicationDirectory) error {
	if r == nil || r.policy == nil || r.policyOutage || d == nil || runtime.GOOS != "windows" {
		return nil
	}
	apps, err := d.boxAgentDeclarations(ctx)
	if err != nil {
		log.Printf("rights: the kept box declarations did not read, so no sandbox keeps its own chats: %v", err)
		return nil
	}
	if len(apps) == 0 {
		return nil
	}
	configured := make([]rightspolicy.BoxOwn, 0, len(apps))
	for _, app := range apps {
		if !identity.ValidBoxApp(app) {
			log.Printf("rights: the kept declaration %q is no box application name, so its boxes do not keep their own chats", app)
			continue
		}
		configured = append(configured, rightspolicy.BoxOwn{App: app, Proved: boxOwnProven(app)})
	}
	if len(configured) == 0 {
		return nil
	}
	r.setup.Lock()
	defer r.setup.Unlock()
	return r.policy.ConfigureBoxOwn(configured)
}

// boxAgentDeclarations lists the enabled kept declarations whose proven
// Panel manifest carries both a box and an agent section. An unsigned
// runtime lists the compiled preview boxes only.
func (d *applicationDirectory) boxAgentDeclarations(ctx context.Context) ([]string, error) {
	unsigned, err := runtimeUnsigned(ctx)
	if err != nil {
		return nil, err
	}
	if unsigned {
		apps := slices.Sorted(maps.Keys(previewBoxes))
		log.Printf("rights: this runtime is unsigned, so only the compiled preview boxes %v keep their own chats", apps)
		return apps, nil
	}
	if !d.lockRead(ctx) {
		return nil, ctx.Err()
	}
	var names []string
	if d.v3 != nil {
		for name, entry := range d.v3.entries {
			if entry.State == "enabled" {
				names = append(names, name)
			}
		}
	}
	d.mu.RUnlock()
	slices.Sort(names)
	var apps []string
	for _, name := range names {
		reading := d.readPanel(ctx, name)
		if reading.Outcome == wire.OutcomePage && reading.Manifest != nil && reading.Manifest.Box != nil && panelHasAgentSection(reading.Manifest) {
			apps = append(apps, name)
		}
	}
	return apps, nil
}
