//go:build darwin

package userpackage

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// On macOS a package holds the helper's signed app bundle with its manifests
// as sealed resources. Install places it whole in the account's
// integrations folder, ~/.local/lib/openabstractions/integrations/<helper>/,
// returns the bundle's executable, and the installed bundle still passes
// codesign's strict check.
func TestInstallPlacesTheSignedHelperBundle(t *testing.T) {
	home, err := os.MkdirTemp("", "oa-userpackage-")
	if err != nil {
		t.Fatal(err)
	}
	home, _ = filepath.EvalSymlinks(home)
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	saved := coreInstalled
	coreInstalled = func() bool { return true }
	t.Cleanup(func() { coreInstalled = saved })

	const helper = "oa-claude-integration"
	folder := filepath.Join(t.TempDir(), helper)
	bundle := filepath.Join(folder, helper+".app")
	contents := filepath.Join(bundle, "Contents")
	for _, dir := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(contents, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	image, err := os.ReadFile("/bin/echo")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"MacOS/" + helper:                        image,
		"Resources/OA_APPLICATION_MANIFEST.json": []byte(`{"name":"oa-claude-integration"}`),
		"Resources/OA_PANEL_MANIFEST.json":       []byte(`{}`),
		"Info.plist": []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>` +
			`<key>CFBundleExecutable</key><string>` + helper + `</string><key>CFBundleIdentifier</key><string>com.openabstractions.test.` + helper + `</string>` +
			`<key>CFBundlePackageType</key><string>APPL</string></dict></plist>`),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(contents, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--options", "runtime,library", bundle).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, out)
	}

	program, err := Install(folder, "0.9.1", "OpenAbstractions for Claude")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "lib", "openabstractions", "integrations", helper, integrations.HelperProgram("darwin", helper))
	if program != want {
		t.Fatalf("installed program %s, want %s", program, want)
	}
	if want := filepath.Join(home, ".local", "lib", "openabstractions", "integrations"); integrations.AccountFolder() != want {
		t.Fatalf("account integrations folder %s, want %s", integrations.AccountFolder(), want)
	}
	installed := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(program))))
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", "--deep", installed).CombinedOutput(); err != nil {
		t.Fatalf("the installed bundle fails codesign: %v\n%s", err, out)
	}
	if err := Uninstall(helper); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(installed)); !os.IsNotExist(err) {
		t.Fatalf("the helper's folder stays after Uninstall: %v", err)
	}
}
