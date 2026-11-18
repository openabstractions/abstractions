//go:build !windows && !linux && (!darwin || !cgo)

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

func TestApplicationManifestNativeReaderIsExplicitlyUnsupported(t *testing.T) {
	h, err := oasetup.OpenSignedApplicationManifest(context.Background(), fileid.Self, "/unopened")
	if h != nil || !errors.Is(err, oasetup.ErrApplicationManifestUnsupported) {
		t.Fatalf("%v %v", h, err)
	}
}
