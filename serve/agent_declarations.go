package main

import (
	"slices"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
)

// connectorEntryName reports an applications@3 entry under a roster
// connector's own name. A connector name names the connector, its routing
// label and its inbox, and never a declaration; the declaration is under
// AgentDeclarationName (A5-IDENTITY 2, extended to every roster agent by
// ruling 2026-12-05 batch-2 7(a)).
func connectorEntryName(name string) bool {
	return slices.Contains(nativecli.AgentApplicationBases(), name)
}

// boxedConnector reports whether application is the roster connector whose
// declaration names the box app of the box subject scope: a box of an agent
// app reaches messages as that app's connector (A5-IDENTITY 1).
func boxedConnector(application, scope string) bool {
	app, _, exact := identity.ParseBoxSubject(scope)
	return exact && app != "" && nativecli.AgentDeclarationName(application) == app
}

// rosterDeclaration is one roster agent's applications@3 declaration
// (RULING-2026-12-05-batch-2 7(a)). signedSelf marks the agent whose own
// OA-signed connector image declares it: its declaration registers itself
// from that signed image and joins its legacy entry with the declaring and
// host proof. The other roster agents keep their connector byte check, so
// only the operator registers their declaration and nothing registers
// itself under their names.
type rosterDeclaration struct {
	name, connector string
	signedSelf      bool
}

func rosterDeclarations() []rosterDeclaration {
	bases := nativecli.AgentApplicationBases()
	roster := make([]rosterDeclaration, 0, len(bases))
	for _, base := range bases {
		roster = append(roster, rosterDeclaration{name: nativecli.AgentDeclarationName(base), connector: base, signedSelf: base == catalogueAgentApplication})
	}
	return roster
}

func rosterDeclarationFor(name string) (rosterDeclaration, bool) {
	for _, r := range rosterDeclarations() {
		if r.name == name {
			return r, true
		}
	}
	return rosterDeclaration{}, false
}

// rosterDeclarationName reports a roster agent's declaration name, which may
// carry a legacy join stage.
func rosterDeclarationName(name string) bool {
	_, ok := rosterDeclarationFor(name)
	return ok
}

// rosterSignedSelf reports a declaration name that registers itself only
// from its signed declaring image.
func rosterSignedSelf(name string) bool {
	r, ok := rosterDeclarationFor(name)
	return ok && r.signedSelf
}
