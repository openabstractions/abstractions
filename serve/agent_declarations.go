package main

import (
	"log"
	"runtime"
	"slices"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// connectorEntryName reports an applications@3 entry under a roster
// connector's own name. A connector name names the connector, its routing
// label and its inbox, and never a declaration; the declaration is under
// AgentDeclarationName (A5-IDENTITY 2, extended to every roster agent by
// ruling 2026-12-05 batch-2 7(a)).
func connectorEntryName(name string) bool {
	return slices.Contains(integrations.Helpers(), name)
}

// boxedConnector reports whether application is the roster connector whose
// declaration names the box app of the box subject scope: a box of an agent
// app reaches messages as that app's connector (A5-IDENTITY 1).
func boxedConnector(application, scope string) bool {
	app, _, exact := identity.ParseBoxSubject(scope)
	return exact && app != "" && (application == app || integrations.NameOf(application) == app)
}

// catalogueReadable reports whether the compiled integration catalogue
// decoded. While it is false every self-registration is refused, whatever
// the name, and the operator path keeps working.
var catalogueReadable = integrations.Readable

// rosterDeclaration is one catalogue integration's applications@3
// declaration. signedSelf marks the entry
// whose own helper image registers its declaration: the catalogue's
// self_registers entry with the OA release signer. Its declaration
// registers itself from that signed image and joins its legacy entry with
// the declaring and host proof. Every other catalogue name registers only
// through the operator path with the person's Keep.
type rosterDeclaration struct {
	name, connector string
	signedSelf      bool
}

// Every catalogue name is protected. An entry with no helper image on this
// system has an empty connector and still registers only through the
// operator path.
func rosterDeclarations() []rosterDeclaration { return rosterDeclarationsOf(integrations.All()) }

func rosterDeclarationsOf(all []integrations.Integration) []rosterDeclaration {
	roster := make([]rosterDeclaration, 0, len(all))
	for _, e := range all {
		connector := integrations.HelperBase(e, runtime.GOOS)
		roster = append(roster, rosterDeclaration{name: e.Name, connector: connector, signedSelf: connector != "" && e.Name == catalogueHostParty})
	}
	return roster
}

// selfRegisteringIntegration names the one catalogue entry whose helper
// image registers itself. Only the OA release signer is proven by the
// runtime's held image check; an entry naming another signer, or a second
// self-registering entry, registers through the operator path and logs once.
func selfRegisteringIntegration(all []integrations.Integration) string {
	name := ""
	for _, e := range all {
		if !e.SelfRegisters {
			continue
		}
		switch {
		case e.Signer != integrations.ReleaseSigner:
			log.Printf("integrations: %s self-registration needs signer %s; it registers through the operator path", e.Name, integrations.ReleaseSigner)
		case name != "":
			log.Printf("integrations: %s self-registration skipped; %s already self-registers", e.Name, name)
		default:
			name = e.Name
		}
	}
	return name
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
