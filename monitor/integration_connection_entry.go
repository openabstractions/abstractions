package main

import (
	"log"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// integrationEntry is what an integration's connection page shows about it:
// the catalogue entry's name and title, and the description its agent
// section declares in the Panel manifest.
type integrationEntry struct {
	party, title, scope string
}

// integrationEntryOf reads name's entry from the catalogue and the
// description from the core's compiled copy of its Panel manifest. A missing
// entry or description leaves that field empty and writes one log line.
func integrationEntryOf(name string) integrationEntry {
	entry := integrationEntry{party: name}
	found, ok := integrations.Named(name)
	if !ok {
		log.Printf("connections: %s is not in the integration catalogue", name)
		return entry
	}
	entry.title = found.Title
	entry.scope = agentSectionDescription(name)
	return entry
}

// agentSectionDescription is the description of the agent section in the
// compiled Panel manifest of name, or "" with one log line.
func agentSectionDescription(name string) string {
	raw, ok := integrations.Manifest(name)
	if ok {
		panel, err := manifest.ParsePanelManifest(raw, name, nil)
		if err == nil && panel.Panel != nil {
			for _, section := range panel.Panel.Sections {
				if section.Kind == registrationwire.PanelSectionKindAgent && section.Description != "" {
					return section.Description
				}
			}
		}
	}
	log.Printf("connections: the Panel manifest of %s declares no agent description", name)
	return ""
}
