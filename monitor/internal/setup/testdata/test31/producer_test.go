package setup

// Place this file in an isolated source tree at the exact 0.8.0 (bf142588e9)
// or 0.8.1 (fecc3256e4) release source, in monitor/internal/setup, and run
// TestTest31ProduceOldPictureStoreRecords with OA_TEST31_OUT set to an
// absolute empty folder and OA_TEST31_VERSION to that version. That
// version's own registerPictureStoreAt saves each record. The registry is
// that version's own test stand-in, theNoiseRegistryFake; it writes no
// record and no file. Nobody edits the saved journal.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func TestTest31ProduceOldPictureStoreRecords(t *testing.T) {
	out, version := os.Getenv("OA_TEST31_OUT"), os.Getenv("OA_TEST31_VERSION")
	if out == "" || !filepath.IsAbs(out) || version == "" {
		t.Skip("set OA_TEST31_OUT to an absolute folder and OA_TEST31_VERSION")
	}
	// The fixture home goes below the shared Public folder, so the records
	// name no person's account. The producer creates and removes it.
	public := os.Getenv("PUBLIC")
	if public == "" || !filepath.IsAbs(public) {
		t.Skip("the Windows Public folder is required")
	}
	base := filepath.Join(public, "Documents", "oa-test31")
	if _, err := os.Lstat(base); err == nil {
		t.Fatalf("%s already exists", base)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	for _, variant := range []string{"confirmed", "lost-reply"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			temp := filepath.Join(base, version)
			if err := os.MkdirAll(temp, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMP", temp)
			t.Setenv("TEMP", temp)
			t.Setenv("GOTMPDIR", temp)
			j, _, _, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(pyTorchModelStage(home), 0o700); err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(home.Data, "program", "inventoryd.exe")
			if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(program, []byte("inert image"), 0o600); err != nil {
				t.Fatal(err)
			}
			registry := &theNoiseRegistryFake{readiness: fwire.DeclarationReadinessIdle, declareOutcome: fwire.DeclarationEditOutcomeApplied}
			if variant == "lost-reply" {
				registry.declareError = errors.New("the registry reply was lost")
			}
			old := setupEngineRegistry
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			t.Cleanup(func() { setupEngineRegistry = old })
			err = registerPictureStoreAt(ctx, j, home, program)
			if (variant == "confirmed") != (err == nil) || registry.declares != 1 {
				t.Fatalf("%s: %v, %d declares", variant, err, registry.declares)
			}
			journal, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			folder := filepath.Join(out, version, variant)
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "plan.json"), journal, 0o600); err != nil {
				t.Fatal(err)
			}
			receipt, err := json.MarshalIndent(map[string]string{"version": version, "home": home.Data,
				"config": home.Config, "program": program, "registry": "theNoiseRegistryFake"}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "receipt.json"), append(receipt, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}
