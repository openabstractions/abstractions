package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
)

// The applications@2 route reads a protected name's trust and its pin from
// one hold. A file changed between the two reads is refused: the hold keeps
// writers out, and a change that lands anyway fails the recheck.
func TestLegacyRouteReadsTrustAndPinFromOneHold(t *testing.T) {
	self := testProgram(t)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "oa-claude-integration.exe")
	if err := os.WriteFile(program, data, 0o755); err != nil {
		t.Fatal(err)
	}
	saved := legacyHeldPin
	t.Cleanup(func() { legacyHeldPin = saved })
	swapped := false
	legacyHeldPin = func(ctx context.Context, held *oasetup.HeldApplicationManifest, program string) (applicationLegacyPin, error) {
		if f, err := os.OpenFile(program, os.O_WRONLY|os.O_APPEND, 0); err == nil {
			_, werr := f.Write([]byte("swapped"))
			swapped = werr == nil
			_ = f.Close()
		}
		return saved(ctx, held, program)
	}
	d := &applicationDirectory{imageTrust: func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }}
	pin, err := d.observeLegacyPinAdmitted(context.Background(), program, "oa-claude-integration")
	if swapped && (err == nil || !errors.Is(err, oasetup.ErrTrustNotRead)) {
		t.Fatalf("a file changed between the trust read and the pin read registered: pin %+v, err %v", pin, err)
	}
	if !swapped && err != nil {
		t.Fatalf("the held image was refused: %v", err)
	}
}
