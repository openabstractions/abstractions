package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// applicationTurnedOffReason is the refusal word a feature call of a
// turned-off app carries after rights:not_granted.
const applicationTurnedOffReason = "application:turned_off"

// turnedOffActivity paces the Activity line of turned-off apps' refused
// calls: one per app and pace interval.
type turnedOffActivity struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// due reports whether app's line is due at now, and records it when it is.
func (p *turnedOffActivity) due(app string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[string]time.Time{}
	}
	if at, ok := p.last[app]; ok && now.Before(at.Add(firstUseRefuseInterval)) {
		return false
	}
	p.last[app] = now
	return true
}

// silencedTurnedOff reports whether program belongs to an app the person
// turned off. It records application:turned_off on the call's refusal
// collector, which every refusing service reads, and nothing is asked.
func (r *runtimeRights) silencedTurnedOff(ctx context.Context, program string) bool {
	if r == nil || r.turnedOff == nil {
		return false
	}
	if _, off := r.turnedOff(ctx, program); !off {
		return false
	}
	inference.AskedFrom(ctx).Cause(applicationTurnedOffReason)
	return true
}

// turnedOffProgram reports the title of the one app the person turned off
// whose Turn off record matches program, with its file key. Turn off
// removed the registration, so the match runs through the record. A record
// counts when it names the current install, or when the app has no install
// record. An app registered again is on and asks as usual. A program file that two or more apps hold, registered or turned
// off, matches none and keeps its questions.
func (d *applicationDirectory) turnedOffProgram(ctx context.Context, program string) (string, bool) {
	_, title, off := d.turnedOffApplication(ctx, program)
	return title, off
}

// turnedOffApplication is turnedOffProgram with the name of the app the
// person turned off.
func (d *applicationDirectory) turnedOffApplication(ctx context.Context, program string) (string, string, bool) {
	if d == nil || d.v3 == nil || program == "" {
		return "", "", false
	}
	key := identity.ProgramKey(program)
	all, err := d.v3.readRemovals(ctx)
	if err != nil {
		slog.Warn("applications: Turn off records unreadable; the call keeps its question", "program", program, "error", err)
		return "", "", false
	}
	holders := map[string]bool{}
	var off applicationRemoval
	found := false
	for _, r := range all.Removals {
		if !applicationRegistrationPrograms(r.Program, program, r.FileKey, key) {
			continue
		}
		holders[r.Application] = true
		install := d.integrationInstallOf(r.Application).Install
		if install == "" || r.Install == install {
			off, found = r, true
		}
	}
	// A provider facet the person turned off holds the file too.
	facets := map[string]bool{}
	var facet facetTurnOff
	for _, f := range all.Facets {
		if applicationRegistrationPrograms(f.Program, program, f.FileKey, key) {
			facets[f.Facet], facet = true, f
		}
	}
	if !found && len(facets) == 0 {
		return "", "", false
	}
	if !d.lockRead(ctx) {
		return "", "", false
	}
	for name, f := range d.v3.files {
		if applicationRegistrationPrograms(f.Source.Program, program, f.Source.FileKey, key) {
			holders[name] = true
		}
	}
	_, live := d.v3.files[off.Application]
	providerOn := d.liveProviderHoldersLocked(program, key, facets)
	d.mu.RUnlock()
	// Silence needs every holder off: no live app, no provider on, and at
	// most one turned-off app, whose title the answer names.
	if live && found || providerOn || len(holders) > 1 || len(holders) == 1 && !found {
		return "", "", false
	}
	if !found {
		off = applicationRemoval{Application: facet.Facet, Title: facet.Facet}
	}
	title := off.Title
	if title == "" {
		title = off.Application
	}
	if d.turnedOffPace.due(off.Application, time.Now()) && d.activity != nil {
		d.activity("application.turned_off.refused", title+" is turned off in OpenAbstractions. Turn it on under Apps.", map[string]string{"app": off.Application})
	}
	return off.Application, title, true
}
