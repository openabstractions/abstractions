package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// An account copy named through a junction to the account folder is still
// checked through its held file.
func TestHeldAccountCopyThroughAJunctionIsChecked(t *testing.T) {
	account := filepath.Join(t.TempDir(), "integrations")
	path := filepath.Join(account, "oa-claude-integration", "oa-claude-integration.exe")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("helper"), 0o644); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(t.TempDir(), "elsewhere")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, account).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	previous, previousUser, previousSelf, previousHeld := installedIntegrationsFolder, installedUserIntegrationsFolder, runningSigner, heldCopySigner
	installedIntegrationsFolder = func() string { return "" }
	installedUserIntegrationsFolder = func() string { return account }
	runningSigner = func() (string, bool) { return "OpenAbstractions", true }
	heldCopySigner = func(*os.File) (string, bool) { return "Other", true }
	t.Cleanup(func() {
		installedIntegrationsFolder, installedUserIntegrationsFolder, runningSigner, heldCopySigner = previous, previousUser, previousSelf, previousHeld
	})
	through := filepath.Join(junction, "oa-claude-integration", "oa-claude-integration.exe")
	held, err := os.Open(through)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := heldAccountCopyChecked(AgentClaude, through, held); err == nil {
		t.Fatal("a swapped copy named through a junction was taken")
	}
}
