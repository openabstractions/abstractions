package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// linuxInstall lays out today's real Linux layout in a temporary folder: the
// package's tools and catalogs folders, which the test treats as
// machine-owned, and the person's <config>/agent-integrations.
type linuxInstall struct {
	tools, catalogs, copies string
}

func newLinuxInstall(t *testing.T) linuxInstall {
	t.Helper()
	root := t.TempDir()
	in := linuxInstall{tools: filepath.Join(root, "opt", "tools"), catalogs: filepath.Join(root, "opt", "catalogs"), copies: filepath.Join(root, "home", "config", "agent-integrations")}
	for _, dir := range []string{in.tools, in.catalogs, in.copies} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	machine := filepath.Join(root, "opt")
	owned := func(path string) error {
		if path == machine || strings.HasPrefix(path, machine+string(filepath.Separator)) {
			return nil
		}
		return os.ErrPermission
	}
	savedFolders, savedFile, savedFolder := runtimeInstallFolders, machineOwnedFile, machineOwnedFolder
	runtimeInstallFolders = func() (string, string) { return in.tools, in.catalogs }
	machineOwnedFile, machineOwnedFolder = owned, owned
	t.Cleanup(func() {
		runtimeInstallFolders, machineOwnedFile, machineOwnedFolder = savedFolders, savedFile, savedFolder
	})
	return in
}

// gatewayBytes is a native executable: this test's own image, with extra
// bytes that stand for another build.
func gatewayBytes(t *testing.T, build string) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, build...)
}

func writeProgram(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// agentTrust reads the copy through the production agent image read and
// judges it as enrollment does.
func agentTrust(t *testing.T, program string) error {
	t.Helper()
	image, err := readApplicationAgentImage(context.Background(), program, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &applicationDirectory{}
	return d.agentImageTrust(context.Background(), image)
}

func TestLinuxAgentIntegrationsCopyHoldsProtectedName(t *testing.T) {
	in := newLinuxInstall(t)
	current, published, other := gatewayBytes(t, "0.9.1"), gatewayBytes(t, "0.9.0"), gatewayBytes(t, "same account")
	writeProgram(t, filepath.Join(in.tools, "openabstractions-mcp"), current)
	if err := os.WriteFile(filepath.Join(in.catalogs, "published.sha256"),
		[]byte("floor 0.9.0\n"+sha256Hex(published)+" openabstractions-mcp 0.9.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fresh := filepath.Join(in.copies, "oa-claude-integration")
	writeProgram(t, fresh, current)
	if err := agentTrust(t, fresh); err != nil {
		t.Fatalf("a fresh Connect's copy of the installed gateway was not vouched for: %v", err)
	}

	carried := filepath.Join(in.copies, "oa-codex-integration")
	writeProgram(t, carried, published)
	if err := agentTrust(t, carried); err != nil {
		t.Fatalf("a 0.9.0 copy that published.sha256 lists lost its vouch across the update: %v", err)
	}

	impostor := filepath.Join(in.copies, "oa-opencode-integration")
	writeProgram(t, impostor, other)
	if err := agentTrust(t, impostor); readingOf(err) != trustKnownUntrusted {
		t.Fatalf("a same-account program with other bytes was not refused: %v", err)
	}
}

// A person who skipped releases keeps a helper copied two releases back:
// published.sha256 lists it, and the floor has not risen past it.
func TestSkippedReleaseHelperStaysConnected(t *testing.T) {
	in := newLinuxInstall(t)
	writeProgram(t, filepath.Join(in.tools, "openabstractions-mcp"), gatewayBytes(t, "0.9.2"))
	old := gatewayBytes(t, "0.9.0")
	if err := os.WriteFile(filepath.Join(in.catalogs, "published.sha256"),
		[]byte("floor 0.9.0\n"+sha256Hex(old)+" openabstractions-mcp 0.9.0\n"+sha256Hex(gatewayBytes(t, "0.9.1"))+" openabstractions-mcp 0.9.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	copy := filepath.Join(in.copies, "oa-claude-integration")
	writeProgram(t, copy, old)
	if err := agentTrust(t, copy); err != nil {
		t.Fatalf("a helper from a skipped release lost its vouch: %v", err)
	}
}

// A rollback brings an older package whose outgoing record lists the newer
// build's gateway: the newer copy stays connected, and the older catalog's
// floor does not lower the effective floor.
func TestRollbackKeepsNewerCopyConnected(t *testing.T) {
	in := newLinuxInstall(t)
	newer := gatewayBytes(t, "0.9.2")
	writeProgram(t, filepath.Join(in.tools, "openabstractions-mcp"), gatewayBytes(t, "0.9.1"))
	for name, text := range map[string]string{
		"published.sha256": "floor 0.9.0\n",
		"0.9.2.sha256":     "floor 0.9.1\n" + sha256Hex(newer) + " openabstractions-mcp 0.9.2\n",
	} {
		if err := os.WriteFile(filepath.Join(in.catalogs, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copy := filepath.Join(in.copies, "oa-claude-integration")
	writeProgram(t, copy, newer)
	if err := agentTrust(t, copy); err != nil {
		t.Fatalf("the newer build's copy was dropped by the rollback: %v", err)
	}
	_, catalogs := runtimeInstallFolders()
	if floor := readUnixPackageCatalogs(t.Context(), catalogs).floor.String(); !strings.HasPrefix(floor, "0.9.1") {
		t.Fatalf("the rollback lowered the floor to %s", floor)
	}
}

// A published.sha256 in a folder the account can write vouches for nothing.
func TestAccountWritableCatalogVouchesNothing(t *testing.T) {
	in := newLinuxInstall(t)
	old := gatewayBytes(t, "0.9.0")
	loose := filepath.Join(filepath.Dir(in.copies), "catalogs")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loose, "published.sha256"), []byte("floor 0.9.0\n"+sha256Hex(old)+" openabstractions-mcp 0.9.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runtimeInstallFolders = func() (string, string) { return in.tools, loose }
	copy := filepath.Join(in.copies, "oa-claude-integration")
	writeProgram(t, copy, old)
	if err := agentTrust(t, copy); readingOf(err) != trustKnownUntrusted {
		t.Fatalf("an account-writable catalog vouched: %v", err)
	}
}
