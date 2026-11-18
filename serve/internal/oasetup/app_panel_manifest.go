package oasetup

import (
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
)

// ParseApplicationPanel checks raw against the application manifest's name
// and against the commands appManifest, that manifest's bytes, offers. An
// image without the document declares nothing.
func ParseApplicationPanel(raw []byte, application string, appManifest []byte) (*registrationwire.PanelManifest, error) {
	if raw == nil {
		return nil, nil
	}
	return manifest.ParsePanelManifest(raw, application, ApplicationOffers(appManifest))
}

// ApplicationOffers is the commands an application manifest's offers
// declare, read as keptClassDeclaredRaw reads a stored manifest. A manifest
// that does not decode offers none, so a section input naming a command
// refuses.
func ApplicationOffers(raw []byte) []appmodel.DeclaredCommand {
	current, _ := ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return nil
	}
	return m.Offers.Commands
}
