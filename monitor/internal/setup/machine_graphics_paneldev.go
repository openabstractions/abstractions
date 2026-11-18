//go:build paneldev

package setup

import (
	"os"
	"strings"
)

// A developer Panel reads its display adapters' hardware ids from
// OA_PANELDEV_DISPLAY_ADAPTERS when it is set, separated by semicolons, so
// a review picture can show Setup on another PC's graphics card.
func init() {
	if ids := os.Getenv("OA_PANELDEV_DISPLAY_ADAPTERS"); ids != "" {
		machineGraphics = func() ([]string, error) { return strings.Split(ids, ";"), nil }
	}
}
