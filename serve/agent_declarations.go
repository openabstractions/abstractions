package main

import (
	"log"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// boxedConnector reports whether application is the roster connector whose
// declaration names the box app of the box subject scope: a box of an agent
// app reaches messages as that app's connector (A5-IDENTITY 1).
func boxedConnector(application, scope string) bool {
	app, _, exact := identity.ParseBoxSubject(scope)
	return exact && app != "" && (application == app || integrations.NameOf(application) == app)
}

// catalogueBoxOf is the catalogue's box pairing for a helper base: the box
// app whose roster connector it is. declared is true only for a pairing a
// test fixture vouches for; in production the box app's own registration
// proves its box (boxRosterConnector).
var catalogueBoxOf = func(helper string) (box string, declared bool) {
	return integrations.NameOf(helper), false
}

// boxRosterConnector reports whether application's chats are launcher
// chats: application is the catalogue connector of a box app whose own
// registration declares a box with a proven image, or an app the catalogue
// does not list whose own registration declares one, as registered answers
// it. Without registered, nothing is proven and the answer is false. The
// runtime keeps those chats in the launching program's roster, only the
// bound program opens their context, and a closed chat answers with its
// retained title.
func boxRosterConnector(application string, registered func(string) bool) bool {
	box, declared := catalogueBoxOf(application)
	switch {
	case declared:
		return true
	case registered == nil:
		return false
	case box != "":
		return registered(box)
	}
	return integrations.HelperOf(application) == "" && registered(application)
}

// catalogueReadable reports whether the compiled integration catalogue
// decoded. While it is false every self-registration is refused, whatever
// the name, and the operator path keeps working.
var catalogueReadable = integrations.Readable

// selfRegisteringIntegration names the one catalogue entry whose helper
// image registers itself. The runtime's held image check proves that image
// by the OA release signer. A second self-registering entry registers
// through the operator path and logs once.
func selfRegisteringIntegration(all []integrations.Integration) string {
	name := ""
	for _, e := range all {
		if !e.SelfRegisters {
			continue
		}
		switch {
		case name != "":
			log.Printf("integrations: %s self-registration skipped; %s already self-registers", e.Name, name)
		default:
			name = e.Name
		}
	}
	return name
}
