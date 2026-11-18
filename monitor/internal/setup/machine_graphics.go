package setup

import (
	"fmt"
	"slices"

	"github.com/openabstractions/abstraction-provider-kit/go/gpufamily"
)

// machineGraphics lists this computer's display adapters by their hardware
// ids (gpufamily.DisplayAdapters); tests replace it.
var machineGraphics = gpufamily.DisplayAdapters

// graphicsOf is the families of the given hardware ids, such as
// PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1 (gpufamily.Of).
func graphicsOf(hardware []string) []string { return gpufamily.Of(hardware) }

// graphicsBlockers names each selected application choice built for a
// graphics family this computer's display adapters lack. A plan built for
// the gfx1151 runtime component requires a display adapter in that family.
func (c Catalog) graphicsBlockers(selected map[AppID]bool, families []string) []string {
	var blockers []string
	for _, choice := range c.Choices {
		if choice.Application && choice.Graphics != "" && selected[choice.ID] && !slices.Contains(families, choice.Graphics) {
			blockers = append(blockers, fmt.Sprintf("%s needs %s graphics and is not offered on this computer.", choice.Name(), graphicsName(choice.Graphics)))
		}
	}
	return blockers
}

// graphicsName is family's name for a person (gpufamily.Name).
func graphicsName(family string) string { return gpufamily.Name(family) }

// machineFamilies is this computer's graphics families; an unreadable card
// fits no graphics-specific package.
func machineFamilies() []string {
	hardware, err := machineGraphics()
	if err != nil {
		return nil
	}
	return graphicsOf(hardware)
}

// Offered is whether this computer's graphics card fits app's choice, so the
// Panel offers it.
func (c Catalog) Offered(app AppID) bool {
	return len(c.graphicsBlockers(map[AppID]bool{app: true}, machineFamilies())) == 0
}

// engineFits is whether engine's choice fits a computer with the given
// graphics families.
func (c Catalog) engineFits(engine AppID, families []string) bool {
	for _, choice := range c.Choices {
		if choice.ID == engine {
			return choice.Graphics == "" || slices.Contains(families, choice.Graphics)
		}
	}
	return false
}
