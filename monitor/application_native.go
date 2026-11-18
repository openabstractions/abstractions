package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// An installer's --register-application or --remove-application run shows
// nothing (VISION 2026-10-06, amended 2026-11-10). The runtime owns the
// add-only permission check for a newly created entry.
//   - A registration the Applications service applies is connected: a new
//     name, or the same program registering its name again, which the service
//     updates in place and keeps as kept.
//   - A refused registration waits in Apps as Not connected with Connect: a
//     name another program holds (conflict, the entry stays as it is), or a
//     runtime that could not be reached. Connect replaces only on the click.
//   - A title that reads as OpenAbstractions is refused, logged and listed
//     in Activity.
//   - An uninstaller removes its own program's entry and lists the removal in
//     Activity. It logs a refusal for another program's entry. A missing entry
//     in the Panel's list leaves the request waiting and is listed in Activity
//     as unconfirmed.

// removedIntakeLine is the Activity outcome of an installer's request for an
// app the person removed; Apps lists it under Removed with Connect.
const removedIntakeLine = "you removed it. Connect it under Removed in Apps to bring it back"

// errApplicationNotChanged ends a run whose request left the entry as it was.
var errApplicationNotChanged = errors.New("the application entry was not changed")

// errNativeOwned is a request whose name the app's own applications@3
// registration holds (application_native_owner.go).
var errNativeOwned = errors.New("the app's own registration holds this name")

// applyApplicationRequest applies an installer's one request without asking.
func (p *servicePanel) applyApplicationRequest(ctx context.Context, request applicationStart) error {
	if request.register != nil {
		return p.applyApplicationRegistration(ctx, request)
	}
	if request.remove != "" {
		return p.applyApplicationRemoval(ctx, request.remove, request.recorded)
	}
	return nil
}

// applyApplicationRegistration registers the installer's manifest through
// the Panel's application.manage; a refusal is logged and listed in Activity.
func (p *servicePanel) applyApplicationRegistration(ctx context.Context, request applicationStart) error {
	pending := *request.register
	if reservedTitle(pending.Title) {
		slog.Info("{app} is not connected: {reserved_title_refusal}", "component", "apps", "app", pending.Name, "reserved_title_refusal", reservedTitleRefusal)
		p.appActivity.add(applicationActivity{App: pending.Title, Program: pending.Program,
			What: "Its installer asked to connect it", Outcome: "Couldn't connect: the title is a name OpenAbstractions uses for itself"})
		return fmt.Errorf("%w: %s", errApplicationNotChanged, reservedTitleRefusal)
	}
	message, err := p.connectApplication(ctx, pending)
	if err == nil {
		slog.Warn("panel failed", "component", "panel", "cause", message)
		return nil
	}
	if errors.Is(err, errNativeOwned) {
		// The app's own applications@3 registration is its one entry.
		slog.Info("{app} is connected through its own registration", "component", "apps", "app", pending.Name)
		return nil
	}
	slog.Warn("{app} is not connected: {cause}", "component", "apps", "app", pending.Name, "cause", err)
	p.appActivity.add(applicationActivity{App: pending.Title, Program: pending.Program,
		What: "Its installer asked to connect it", Outcome: "Couldn't connect: " + err.Error()})
	return fmt.Errorf("%w: %w", errApplicationNotChanged, err)
}

// connectApplication is the create-only Register of a manifest that holds no
// question: applied for a free name and for the same program's own name,
// conflict for a name another program holds.
func (p *servicePanel) connectApplication(ctx context.Context, pending fwire.ApplicationDescriptor) (string, error) {
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		return "", err
	}
	change, err := apps.Register(ctx, pending)
	if err != nil {
		return "", err
	}
	switch change.Outcome {
	case fwire.ApplicationOutcomeApplied:
		return pending.Title + " is connected to OpenAbstractions.", nil
	case fwire.ApplicationOutcomeConflict:
		if nativeOwns(ctx, pending.Name) {
			return "", errNativeOwned
		}
		if change.Reason == "identity" {
			return "", applicationConflict("the program at this path changed since it was connected; the entry was kept")
		}
		return "", applicationConflict("another program is connected under this name; the entry was kept")
	case fwire.ApplicationOutcomeForbidden:
		if change.Reason == "removed" {
			return "", applicationConflict(removedIntakeLine)
		}
	}
	return "", applicationConflict("the application was not registered (" + change.Outcome.String() + ")")
}

// applyApplicationRemoval removes the named entry when it belongs to the
// program the uninstaller installed; recorded is the program the
// installer's record gave it at intake. Any other entry stays, and the
// refusal is logged.
func (p *servicePanel) applyApplicationRemoval(ctx context.Context, name, recorded string) error {
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		slog.Warn("the removal of {app} could not reach the runtime: {cause}", "component", "apps", "app", name, "cause", err)
		return fmt.Errorf("%w: %w", errApplicationNotChanged, err)
	}
	existing, readable := registeredApplication(ctx, apps, name)
	switch {
	case !readable:
		slog.Warn("the removal of {app} could not read the connected apps", "component", "apps", "app", name)
		return fmt.Errorf("%w: the connected apps could not be read", errApplicationNotChanged)
	case existing == nil:
		const unconfirmed = "Its uninstaller couldn't confirm that it was removed"
		p.appActivity.add(applicationActivity{App: name, What: unconfirmed})
		// The installer command logs the returned error once before exiting.
		return fmt.Errorf("%w: %s: %s", errApplicationNotChanged, name, unconfirmed)
	case !p.uninstallerProgram(ctx, name, existing.Program, recorded):
		slog.Warn("the removal of {app} is refused: its entry names {program}, which its uninstaller did not install", "component", "apps", "app", name, "program", existing.Program)
		return fmt.Errorf("%w: the entry belongs to another program", errApplicationNotChanged)
	}
	change, err := apps.Remove(ctx, name)
	if err != nil {
		slog.Warn("the removal of {app} failed: {cause}", "component", "apps", "app", name, "cause", err)
		return fmt.Errorf("%w: %w", errApplicationNotChanged, err)
	}
	if change.Outcome != fwire.ApplicationOutcomeApplied && change.Outcome != fwire.ApplicationOutcomeUnknown {
		slog.Info("the removal of {app} was not applied ({outcome})", "component", "apps", "app", name, "outcome", change.Outcome)
		return fmt.Errorf("%w: %s", errApplicationNotChanged, change.Outcome)
	}
	p.appActivity.add(applicationActivity{App: shownAppTitle(existing.Name, existing.Title, existing.Program), Program: existing.Program,
		What: "Its uninstaller removed it", Outcome: "Removed"})
	slog.Info("removed {app}", "component", "apps", "app", name)
	return nil
}

// uninstallerProgram reports whether program is the one name's installer
// put in place: inside the folder Setup installs name into, the program
// Setup's install record gives name, or installed, the program of the
// manifest the installer recorded for name (installedRecords), read when
// the request arrived. An extension's program lies in its host's folder;
// its installer's Applications record names it.
func (p *servicePanel) uninstallerProgram(ctx context.Context, name, program, installed string) bool {
	r := &p.appRequests
	folder := r.appFolder
	if folder == nil {
		folder = setupAppFolder
	}
	if root := folder(name); root != "" && identity.Inside(program, root) {
		return true
	}
	recorded := ""
	if r.setupProgram != nil {
		recorded = r.setupProgram(name)
	} else {
		recorded = p.stepRecordedProgram(ctx, name)
	}
	if recorded != "" && identity.SameSubjectProgram(program, recorded) {
		return true
	}
	return installed != "" && identity.SameSubjectProgram(program, installed)
}
