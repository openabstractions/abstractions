package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// The Undo of an Activity line for an app Setup kept or a package update it
// applied (CONV-U1). Undo of a Setup Keep asks the runtime about each app
// again (AskConfirmation): an app Setup kept returns to unconfirmed, and the
// person is asked whether to keep it. The setup step keeps no app now
// (ruling 2026-11-28 adopters-declared-only 1.7); lines an earlier Setup
// added keep their Undo.

// setupKeepUndo is the body of the Undo of one Setup Keep line.
type setupKeepUndo struct {
	At   int64    `json:"at"`
	Apps []string `json:"apps"`
}

// undoSetupKeeps answers POST /activity/app-requests: the Undo of the line
// at At, which names the apps Setup kept. The runtime returns each app Setup
// kept to unconfirmed and asks the person about it; the line keeps no Undo.
func (p *servicePanel) undoSetupKeeps(w http.ResponseWriter, r *http.Request) {
	var undo setupKeepUndo
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&undo); err != nil || undo.At == 0 || len(undo.Apps) == 0 {
		http.Error(w, "choose one Setup line to undo", http.StatusBadRequest)
		return
	}
	line, ok := p.appActivity.find(undo.At)
	ctx, cancel := panelCall(r)
	defer cancel()
	// An integration update's Undo (UndoRestores) is now its app's own
	// command, so such a line can no longer be undone here.
	if !ok || !slices.Equal(line.Undo, undo.Apps) || line.UndoRestores {
		http.Error(w, "This Setup line can no longer be undone.", http.StatusConflict)
		return
	}
	if line.UndoRemoves {
		p.undoConnectKeep(w, ctx, undo.At, line)
		return
	}
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	asking, ok := apps.(confirmingApplications)
	if !ok {
		http.Error(w, "this OpenAbstractions cannot ask about an app that added itself", http.StatusConflict)
		return
	}
	for _, name := range line.Undo {
		change, err := asking.AskConfirmation(ctx, name)
		if err != nil {
			panelError(w, err)
			return
		}
		if change.Outcome != fwire.ApplicationOutcomeApplied && change.Outcome != fwire.ApplicationOutcomeUnknown {
			http.Error(w, "OpenAbstractions could not undo this. Try again.", http.StatusConflict)
			return
		}
	}
	p.appActivity.clearUndo(undo.At)
	p.logAction(ctx, "setup.keep_undo", map[string]string{"application.names": strings.Join(line.Undo, ",")})
	panelJSON(w, struct {
		Message string `json:"message"`
	}{"Undone: OpenAbstractions asks whether to keep " + line.App + "."})
}

// undoConnectKeep is the Undo of the line a Connect click's Keep added: it
// removes the registration of each app the line names, when the entry still
// names the line's program. An entry already gone counts as undone.
func (p *servicePanel) undoConnectKeep(w http.ResponseWriter, ctx context.Context, at int64, line applicationActivity) {
	for _, name := range line.Undo {
		apps, err := p.nativeApplicationsForPanel(ctx, name)
		if err != nil {
			panelError(w, err)
			return
		}
		entry, readable := appPageEntry(ctx, apps, name)
		if !readable {
			http.Error(w, "OpenAbstractions could not undo this. Try again.", http.StatusConflict)
			return
		}
		if entry == nil {
			continue
		}
		if line.Program != "" && !identity.SameSubjectProgram(entry.Descriptor.Program, line.Program) {
			http.Error(w, line.App+" was registered again by another program; remove it in Apps.", http.StatusConflict)
			return
		}
		change, err := apps.Remove(ctx, name)
		if err != nil {
			panelError(w, err)
			return
		}
		if change.Outcome != fwire.ApplicationOutcomeApplied && change.Outcome != fwire.ApplicationOutcomeUnknown {
			http.Error(w, "OpenAbstractions could not undo this. Try again.", http.StatusConflict)
			return
		}
	}
	p.appActivity.clearUndo(at)
	p.logAction(ctx, "application.connect_undo", map[string]string{"application.names": strings.Join(line.Undo, ",")})
	panelJSON(w, struct {
		Message string `json:"message"`
	}{"Undone: " + line.App + " was removed from OpenAbstractions."})
}
