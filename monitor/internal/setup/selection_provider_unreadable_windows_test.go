package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// The package check answers with the exit codes lemonaded gives: 2 for a
// definitive refusal, 1 otherwise (the provider's own
// TestPackageCheckOfAnUnreadableFileIsNoRefusal pins that a locked file is
// no refusal). A staged lemond.exe an antivirus scan holds open is no
// refusal: the health check does not finish, the update stays staged, and
// it passes once the file is free.
func TestLockedSelectionProviderProgramKeepsTheUpdateStaged(t *testing.T) {
	f, l := newSelectionProviderUpdate(t)
	selectionProviderCLI = func(ctx context.Context, args ...string) ([]byte, error) {
		if len(args) > 1 && args[0] == "package" && args[1] == "check" {
			if _, err := os.ReadFile(filepath.Join(flagValue(args, "--root"), "lemonade", "lemond.exe")); err != nil {
				return nil, &providerExit{Engine: "Lemonade", Code: 1, Reason: err.Error()}
			}
			return json.Marshal(map[string]any{"version": 1, "ok": true,
				"backend_archive_sha256": f.v2.TestedBackendSHA256, "model_revision": f.v2.TestedModelRevision})
		}
		return l.run(ctx, args...)
	}
	r := f.runner()
	for _, phase := range []Phase{Requested, Verified, Staged} {
		f.advance(r, phase)
	}
	name, err := windows.UTF16PtrFromString(filepath.Join(f.root2, "lemonade", "lemond.exe"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Advance(f.ctx, f.component)
	windows.CloseHandle(h)
	if err == nil || f.effect().Phase != Staged || !f.installed(f.v2, f.root2) {
		t.Fatalf("a locked program retired the staged version: %v %+v", err, f.effect())
	}
	f.advance(r, Checked)
}
