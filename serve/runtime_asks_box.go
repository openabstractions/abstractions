package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/catalogue"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// firstUseProgram is the target program of a first-use question a caller's
// refusal raises: box:<app> for a box, and the caller's own program
// otherwise. An answer about a box applies to every box of its app and never
// to the app outside a box (asks ASK-B1, rights RIGHTS-B1).
func firstUseProgram(program string) string {
	if app, ok := identity.BoxAppSubject(program); ok {
		return app
	}
	return program
}

// firstUseSubject is subject with firstUseProgram's program.
func firstUseSubject(subject rwire.Subject) rwire.Subject {
	subject.Program = firstUseProgram(subject.Program)
	return subject
}

// questionAbout reports whether a first-use question whose target is target
// asks about program: its own question, or for a box, its app's.
func questionAbout(target, program string) bool {
	if identity.ValidOneBoxSubject(program) {
		return target == firstUseProgram(program)
	}
	return oasetup.SamePrograms(target, program)
}

// maxBoxTitle bounds a box's app title in runes (asks BoxDisplay).
const maxBoxTitle = product.MaxSourceTitle

// boxTitleWait bounds the wait for the application directory when a box's
// title is read: a caller that holds the directory gets the app's name.
const boxTitleWait = 200 * time.Millisecond

// boxAppTitle is the person-facing title of a box's app: its registered
// title, else the name it registered with.
func (a *runtimeAsks) boxAppTitle(ctx context.Context, app string) string {
	title := ""
	ctx, cancel := context.WithTimeout(ctx, boxTitleWait)
	defer cancel()
	a.rights.applications.refreshMarkedPublishers(ctx, func(name, _ string) bool { return name == app })
	if d := a.rights.applications; d != nil && d.lock(ctx) {
		descriptor, ok := d.descriptors[app]
		if ok {
			title = d.titledDisplayLocked(descriptor)
		}
		d.unlock()
	}
	if title == "" || !catalogue.ValidQuestionSlot(title) {
		title = app
	}
	if runes := []rune(title); len(runes) > maxBoxTitle {
		title = string(runes[:maxBoxTitle-1]) + "…"
	}
	return title
}

// boxDisplay resolves how the person knows the box subject names, from the
// box's record under the runtime's box root (ASK-B1): "<app> in site",
// with the parent folder when another box of the app has a workspace of that
// name. An unreadable record shows the app alone and writes one log line.
// recorded reports whether the box root holds the box at all.
func (a *runtimeAsks) boxDisplayRecorded(ctx context.Context, subject string) (display asks.BoxDisplay, recorded bool) {
	app, _, _ := identity.ParseBoxSubject(subject)
	display = asks.BoxDisplay{Subject: subject, App: a.boxAppTitle(ctx, app)}
	if a.boxes == "" {
		a.reportBox(fmt.Errorf("asks: no box root; %s is shown as %s", subject, display.App))
		return display, false
	}
	workspaces, unreadable, err := box.Workspaces(a.boxes)
	if err != nil {
		a.reportBox(fmt.Errorf("asks: the box root could not be read (%v); %s is shown as %s", err, subject, display.App))
		return display, false
	}
	workspace, ok := workspaces[subject]
	if !ok {
		for _, s := range unreadable {
			if s == subject {
				a.reportBox(fmt.Errorf("asks: the record of %s could not be read; it is shown as %s", subject, display.App))
				return display, true
			}
		}
		return display, false
	}
	display.Folder, display.Workspace = box.WorkspaceNames(workspaces)[subject], workspace
	if _, valid := asks.BoxDisplayOf(display.Slots()); !valid {
		a.reportBox(fmt.Errorf("asks: the workspace of %s cannot be shown; it is shown as %s", subject, display.App))
		display.Folder, display.Workspace = "", ""
	}
	return display, true
}

// boxDisplay is boxDisplayRecorded's display, for a first-use question a
// box's own refusal raised.
func (a *runtimeAsks) boxDisplay(subject string) asks.BoxDisplay {
	ctx, cancel := context.WithTimeout(context.Background(), decisionBudget)
	defer cancel()
	display, _ := a.boxDisplayRecorded(ctx, subject)
	return display
}

// resolveBox is the asks host's box resolver (asks ResolveBox): a question
// about a box is admitted only for a box recorded under the runtime's box
// root, and pins its display. A box asks about itself alone.
func (a *runtimeAsks) resolveBox(ctx context.Context, peer *identity.Peer, subject string) (asks.BoxDisplay, error) {
	if !identity.ValidOneBoxSubject(subject) {
		return asks.BoxDisplay{}, errors.New("asks: the box slot names no box")
	}
	if own, boxed := identity.BoxSubjectOf(peer); boxed && own != subject {
		return asks.BoxDisplay{}, errors.New("asks: a box asks about itself alone")
	}
	display, recorded := a.boxDisplayRecorded(ctx, subject)
	if !recorded {
		return asks.BoxDisplay{}, fmt.Errorf("asks: no box %s is recorded under the box root", subject)
	}
	return display, nil
}

// ownProgram admits only the runtime's own program on this account: OA's own
// launcher, which runs the runtime's image.
func (a *runtimeAsks) ownProgram(peer *identity.Peer) error {
	subject, err := enforce.SubjectFromPeer(peer)
	self := a.rights.self()
	if err != nil || subject.Account != self.Account || identity.ValidBoxSubject(subject.Program) || !oasetup.SamePrograms(subject.Program, self.Program) {
		return errors.New("asks: only OA's own launcher asks about a box")
	}
	return nil
}

func (a *runtimeAsks) reportBox(err error) {
	if a.report != nil {
		a.report(err)
	}
}
