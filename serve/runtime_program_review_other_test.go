//go:build !windows

package main

import (
	"errors"
	"os"
	"testing"
)

func TestProgramReviewCaptureRefusesUnsupportedPlatform(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	held, digest, err := captureProgramReviewImage(t.Context(), program)
	if held != nil || digest != "" || !errors.Is(err, errApplicationManifestUnsupported) {
		if held != nil {
			held.Close()
		}
		t.Fatalf("capture returned a hold=%t, digest=%q, error=%v", held != nil, digest, err)
	}
}
