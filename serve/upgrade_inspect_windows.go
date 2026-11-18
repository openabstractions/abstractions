package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"io"
)

// This private installer diagnostic shares classification and right admission
// with the real census. It never invokes stop, requestClose, or exclusion write.
func inspectUpgradeCensus(folders []string, ops oasetup.UpgradeCensusOps, output io.Writer) error {
	return oasetup.InspectUpgradeCensusContext(context.Background(), folders, ops, output)
}
