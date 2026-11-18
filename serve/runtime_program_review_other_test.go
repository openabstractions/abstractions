//go:build !windows

package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"
)

func TestProgramReviewCaptureRefusesUnsupportedPlatform(t *testing.T) {
	program := testProgram(t)
	held, digest, err := captureProgramReviewImage(t.Context(), program)
	if held != nil || digest != "" || !errors.Is(err, oasetup.ErrApplicationManifestUnsupported) {
		if held != nil {
			held.Close()
		}
		t.Fatalf("capture returned a hold=%t, digest=%q, error=%v", held != nil, digest, err)
	}
}
