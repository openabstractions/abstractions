//go:build !windows

package main

import (
	"context"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// Retaining an informational Setup milestone requires signed image custody.
// Other platforms use the ordinary tier when that proof is unavailable.
func signedSetupPanel(context.Context, *identity.Peer, fileid.Handle, string) bool {
	return false
}
