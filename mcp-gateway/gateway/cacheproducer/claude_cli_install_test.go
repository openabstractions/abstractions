package cacheproducer

import (
	"os"
	"path/filepath"
	"testing"
)

// claudeCLIFixture writes claude.exe at <root>\Claude-Data\<family>\claude-code\<version>\<build>.
func claudeCLIFixture(t *testing.T, root, version, build string) string {
	t.Helper()
	directory := filepath.Join(root, "Claude-Data", "claude_pzs8sxrjxfjjc", "claude-code", version, build)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(directory, "claude.exe")
	if err := os.WriteFile(program, []byte("inert "+version+" fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	return program
}

// Undo keeps a person's Claude files when Claude Code has updated itself to a
// new version folder of the same installation, and preserves them for any
// other installation or path.
func TestSameClaudeCLIInstallFollowsSelfUpdateOnly(t *testing.T) {
	root := t.TempDir()
	saved := claudeCLIFixture(t, root, "2.1.309", "9078b9c1d466")
	newest := claudeCLIFixture(t, root, "2.1.321", "d020ce1b5d30")
	if !sameCLIInstall(saved, newest) {
		t.Fatal("two versions of one installation compared different")
	}
	other := filepath.Join(t.TempDir(), "Claude-Data", "claude_pzs8sxrjxfjjc", "claude-code", "2.1.309", "abc", "claude.exe")
	if sameCLIInstall(saved, other) {
		t.Fatal("two installations compared the same")
	}
	for _, program := range []string{
		filepath.Join(root, "bin", "claude.exe"),
		filepath.Join(root, "Claude-Data", "Other_family", "claude-code", "2.1.309", "abc", "claude.exe"),
		filepath.Join(root, "Claude-Data", "claude_pzs8sxrjxfjjc", "claude-code", "latest", "abc", "claude.exe"),
		filepath.Join(root, "Claude-Data", "claude_pzs8sxrjxfjjc", "claude-code", "2.1.309", "abc", "node.exe"),
	} {
		if _, ok := cliInstallRoot(program); ok {
			t.Fatal("foreign path treated as Claude's install folder", program)
		}
		if sameCLIInstall(program, newest) {
			t.Fatal("foreign path matched the installation", program)
		}
	}
}
