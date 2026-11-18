//go:build !windows

package product

import "context"

// RegisteredToolFolders has no installer database to read outside Windows.
func RegisteredToolFolders() ([]string, error) { return nil, nil }

// InstalledEngineOffers has no installer records to read outside Windows.
// Package roots there are read by InstalledPackageRoots.
func InstalledEngineOffers(context.Context) ([]EngineOffersFile, error) { return nil, nil }
