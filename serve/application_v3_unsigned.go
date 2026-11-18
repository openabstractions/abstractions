package main

import (
	"context"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
)

// An unsigned program is one Windows cannot attribute to a publisher: its
// image carries no signature, or a signature Windows refuses. Its Register
// pins the SHA-256 and size of the image the platform proved for the
// registering connection, and the entry is registered at once. A new image at the same path re-pins the name at
// its next Register; until then OpenAbstractions starts only the pinned
// image.

// errApplicationV3ImageChanged is an unsigned registration whose current image
// differs from the one it registered with, and which rights does not let
// stand at its path.
var errApplicationV3ImageChanged = errors.New("applications@3: unsigned program changed since it registered")

func applicationImageDigest(v string) bool {
	raw, err := hex.DecodeString(v)
	return err == nil && len(raw) == 32 && strings.ToLower(v) == v
}

// heldPin is the held image's SHA-256 and size.
func (d *applicationDirectory) heldPin(ctx context.Context, h *oasetup.HeldApplicationManifest) (string, int64, error) {
	if d.imagePin != nil {
		return d.imagePin(ctx, h)
	}
	return oasetup.ApplicationHeldPin(ctx, h)
}
