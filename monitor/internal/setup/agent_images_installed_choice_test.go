package setup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// With a machine copy and an account copy of one helper, Connect takes the
// copy that holds the app's name: the higher version, the machine copy at
// equal versions or when a version is missing or unread.
func TestInstalledAgentImagePathTakesTheCopyHoldingTheName(t *testing.T) {
	machine := filepath.Join(t.TempDir(), "integrations")
	account := filepath.Join(t.TempDir(), "integrations")
	file := integrations.HelperProgramHere("oa-claude-integration")
	machinePath := filepath.Join(machine, "oa-claude-integration", file)
	accountPath := filepath.Join(account, "oa-claude-integration", file)
	for _, path := range []string{machinePath, accountPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("helper"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	previous, previousUser, previousVersion, previousSigner := installedIntegrationsFolder, installedUserIntegrationsFolder, installedImageVersion, installedCopySigner
	installedIntegrationsFolder = func() string { return machine }
	installedUserIntegrationsFolder = func() string { return account }
	installedCopySigner = func(string) (string, bool) { return "OpenAbstractions", true }
	t.Cleanup(func() {
		installedIntegrationsFolder, installedUserIntegrationsFolder, installedImageVersion, installedCopySigner = previous, previousUser, previousVersion, previousSigner
	})
	type read struct {
		v   identity.FileVersion
		ok  bool
		err error
	}
	for _, tc := range []struct {
		name             string
		machine, account read
		want             string
	}{
		{"account newer", read{v: identity.FileVersion{0, 9, 1, 24}, ok: true}, read{v: identity.FileVersion{0, 9, 1, 25}, ok: true}, accountPath},
		{"equal", read{v: identity.FileVersion{0, 9, 1, 25}, ok: true}, read{v: identity.FileVersion{0, 9, 1, 25}, ok: true}, machinePath},
		{"machine newer", read{v: identity.FileVersion{0, 9, 1, 26}, ok: true}, read{v: identity.FileVersion{0, 9, 1, 25}, ok: true}, machinePath},
		{"account unversioned", read{v: identity.FileVersion{0, 9, 1, 24}, ok: true}, read{}, machinePath},
		{"account unread", read{v: identity.FileVersion{0, 9, 1, 24}, ok: true}, read{err: errors.New("sharing violation")}, machinePath},
	} {
		installedImageVersion = func(path string) (identity.FileVersion, bool, error) {
			r := tc.machine
			if path == accountPath {
				r = tc.account
			}
			return r.v, r.ok, r.err
		}
		if got, ok := InstalledAgentImagePath(AgentClaude); !ok || got != tc.want {
			t.Errorf("%s: path %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Connect takes a newer account copy only when it carries the machine
// copy's trusted publisher; another publisher, no signature and a publisher
// not read keep the machine copy. A lone account copy is taken when it
// carries this program's publisher, and by an unsigned build as before.
func TestInstalledAgentImagePathTakesOnlyACheckedAccountCopy(t *testing.T) {
	machine := filepath.Join(t.TempDir(), "integrations")
	account := filepath.Join(t.TempDir(), "integrations")
	file := integrations.HelperProgramHere("oa-claude-integration")
	machinePath := filepath.Join(machine, "oa-claude-integration", file)
	accountPath := filepath.Join(account, "oa-claude-integration", file)
	place := func(path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("helper"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	place(accountPath)
	previous, previousUser, previousVersion, previousSigner, previousSelf := installedIntegrationsFolder, installedUserIntegrationsFolder, installedImageVersion, installedCopySigner, runningSigner
	installedIntegrationsFolder = func() string { return machine }
	installedUserIntegrationsFolder = func() string { return account }
	installedImageVersion = func(path string) (identity.FileVersion, bool, error) {
		if path == accountPath {
			return identity.FileVersion{0, 9, 1, 25}, true, nil
		}
		return identity.FileVersion{0, 9, 1, 24}, true, nil
	}
	t.Cleanup(func() {
		installedIntegrationsFolder, installedUserIntegrationsFolder, installedImageVersion, installedCopySigner, runningSigner = previous, previousUser, previousVersion, previousSigner, previousSelf
	})
	type signer struct {
		subject string
		ok      bool
	}
	oa := signer{"OpenAbstractions", true}
	for _, tc := range []struct {
		name                 string
		withMachine          bool
		self, machine, accnt signer
		want                 string
		found                bool
	}{
		{"same publisher", true, oa, oa, oa, accountPath, true},
		{"another publisher", true, oa, oa, signer{"Other", true}, machinePath, true},
		{"unsigned account copy", true, oa, oa, signer{}, machinePath, true},
		{"machine publisher not read", true, oa, signer{}, oa, machinePath, true},
		{"lone copy of this program's publisher", false, oa, signer{}, oa, accountPath, true},
		{"lone copy of another publisher", false, oa, signer{}, signer{"Other", true}, machinePath, true},
		{"lone unsigned copy under a signed program", false, oa, signer{}, signer{}, machinePath, true},
		{"lone unsigned copy under an unsigned build", false, signer{}, signer{}, signer{}, accountPath, true},
	} {
		_ = os.RemoveAll(filepath.Dir(machinePath))
		if tc.withMachine {
			place(machinePath)
		}
		runningSigner = func() (string, bool) { return tc.self.subject, tc.self.ok }
		installedCopySigner = func(path string) (string, bool) {
			if path == accountPath {
				return tc.accnt.subject, tc.accnt.ok
			}
			return tc.machine.subject, tc.machine.ok
		}
		if got, ok := InstalledAgentImagePath(AgentClaude); ok != tc.found || got != tc.want {
			t.Errorf("%s: path %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

// The account copy Connect chose by its path is verified again through the
// held file: a file swapped in after the choice is refused.
func TestHeldAccountCopyIsCheckedThroughItsHandle(t *testing.T) {
	account := filepath.Join(t.TempDir(), "integrations")
	path := filepath.Join(account, "oa-claude-integration", "oa-claude-integration.exe")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("helper"), 0o644); err != nil {
		t.Fatal(err)
	}
	previous, previousUser, previousSigner, previousSelf, previousHeld := installedIntegrationsFolder, installedUserIntegrationsFolder, installedCopySigner, runningSigner, heldCopySigner
	installedIntegrationsFolder = func() string { return "" }
	installedUserIntegrationsFolder = func() string { return account }
	installedCopySigner = func(string) (string, bool) { return "OpenAbstractions", true }
	runningSigner = func() (string, bool) { return "OpenAbstractions", true }
	t.Cleanup(func() {
		installedIntegrationsFolder, installedUserIntegrationsFolder, installedCopySigner, runningSigner, heldCopySigner = previous, previousUser, previousSigner, previousSelf, previousHeld
	})
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	heldCopySigner = func(*os.File) (string, bool) { return "OpenAbstractions", true }
	if err := heldAccountCopyChecked(AgentClaude, path, held); err != nil {
		t.Fatalf("the chosen copy was refused: %v", err)
	}
	heldCopySigner = func(*os.File) (string, bool) { return "Other", true }
	if err := heldAccountCopyChecked(AgentClaude, path, held); err == nil {
		t.Fatal("a copy swapped after the choice was taken")
	}
}
