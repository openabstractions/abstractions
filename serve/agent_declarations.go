package main

import (
	"encoding/json"
	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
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
// app whose roster connector it is, and whether that app's shipped manifest
// declares a box. Tests replace it with a fixture entry.
var catalogueBoxOf = func(helper string) (box string, declared bool) {
	box = integrations.NameOf(helper)
	if box == "" {
		return "", false
	}
	raw, ok := integrations.Manifest(box)
	if !ok {
		return box, false
	}
	var manifest struct {
		Box json.RawMessage `json:"box"`
	}
	if json.Unmarshal(raw, &manifest) != nil {
		return box, false
	}
	return box, len(manifest.Box) != 0 && string(manifest.Box) != "null"
}

// boxRosterConnector reports whether application's chats are launcher
// chats: application is the catalogue connector of a box app whose shipped
// manifest declares a box, or an app the catalogue does not list whose own
// registration declares a box, as registered answers it. The runtime keeps
// those chats in the launching program's roster, only the bound program
// opens their context, and a closed chat answers with its retained title.
func boxRosterConnector(application string, registered func(string) bool) bool {
	if _, declared := catalogueBoxOf(application); declared {
		return true
	}
	return registered != nil && integrations.NameOf(application) == "" &&
		integrations.HelperOf(application) == "" && registered(application)
}

// catalogueReadable reports whether the compiled integration catalogue
// decoded. While it is false every self-registration is refused, whatever
// the name, and the operator path keeps working.
var catalogueReadable = integrations.Readable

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
		case e.Signer != ownpublisher.DevPublisher:
			log.Printf("integrations: %s self-registration needs signer %s; it registers through the operator path", e.Name, ownpublisher.DevPublisher)
		case name != "":
			log.Printf("integrations: %s self-registration skipped; %s already self-registers", e.Name, name)
		default:
			name = e.Name
		}
	}
	return name
}
