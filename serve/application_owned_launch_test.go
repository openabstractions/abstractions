package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestOwnedApplicationImageRequiresLiveBoundTrustedHold(t *testing.T) {
	checked := 0
	program := filepath.Join(t.TempDir(), "fixture.exe")
	image := oasetup.OwnedApplicationImage{Program: program, Code: identity.Code{Trusted: true}, Proof: identity.ProofBound, Recheck: func(context.Context) error { checked++; return nil }, Close: func() error { return nil },
		OwnedApplicationNativeImage: inertNativeImage(t, program)}
	if err := image.Admit(context.Background()); err != nil || checked != 1 {
		t.Fatalf("inert hold %v checks%d", err, checked)
	}
	for _, kind := range []string{"untrusted", "unbound", "interpreter", "named-interpreter", "signed-interpreter-name", "relative", "missing-recheck", "missing-close", "retired"} {
		t.Run(kind, func(t *testing.T) {
			candidate := image
			switch kind {
			case "untrusted":
				candidate.Code.Trusted = false
			case "unbound":
				candidate.Proof = identity.ProofUnmet
			case "interpreter":
				candidate.Code.SharedInterpreter = true
			case "named-interpreter":
				candidate.Program = filepath.Join(filepath.Dir(image.Program), "python.exe")
			case "signed-interpreter-name":
				candidate.Code.OriginalName = "python.exe"
			case "relative":
				candidate.Program = "fixture.exe"
			case "missing-recheck":
				candidate.Recheck = nil
			case "missing-close":
				candidate.Close = nil
			case "retired":
				candidate.Recheck = func(context.Context) error { return errors.New("hold closed") }
			}
			if err := candidate.Admit(context.Background()); err == nil {
				t.Fatal("invalid hold admitted")
			}
		})
	}
}
