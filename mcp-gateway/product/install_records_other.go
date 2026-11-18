//go:build !windows

package product

import "context"

// RegisteredToolFolders has no installer database to read outside Windows.
func RegisteredToolFolders() ([]string, error) { return nil, nil }

// InstalledEngineOffers has no installed-file proof outside Windows yet: the
// Linux verified-install ledger (KK) and a macOS package proof come later
// (rulings AI and AK), and until then the packages show no Download rows.
func InstalledEngineOffers(context.Context) ([]EngineOffersFile, error) { return nil, nil }
