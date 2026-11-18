package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	identity "github.com/openabstractions/abstraction-identity"
)

// sharedGatewayImage reports whether a held registration image is OA's
// shared gateway, which serves many apps and registers as none. Only an
// image OA signed can be the gateway. A signed OriginalFilename names it
// directly; an OA image without one is compared with the installed gateway
// by lookup. A failed lookup refuses only that image: an image another
// publisher signed, or an unsigned one, never reaches the lookup.
func (d *applicationDirectory) sharedGatewayImage(ctx context.Context, program, key string, code identity.Code, proof identity.Proof) (gateway, refused bool) {
	if !ownpublisher.Signed(identity.ImageEvidence{Program: program, FileKey: key, Code: code, Proof: proof}) {
		return false, false
	}
	if code.OriginalName != "" {
		for _, name := range sharedGatewayNames {
			if strings.EqualFold(code.OriginalName, name) {
				return true, false
			}
		}
		return false, false
	}
	if d.agentExcluded == nil {
		return false, false
	}
	excluded, err := d.agentExcluded(ctx, program, key)
	if err != nil {
		slog.Warn("applications: an OA image was refused: the installed gateway could not be read", "program", program, "error", err)
		return false, true
	}
	return excluded, false
}
