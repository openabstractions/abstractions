//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
)

// The declaration counts only from a Panel manifest an administrator alone
// can change, beside a helper the administrator-only check admits. A
// manifest the account can write, as a same-account program could place,
// declares nothing.
func TestAUserWritableIntegrationManifestDeclaresNoHost(t *testing.T) {
	root := t.TempDir()
	machine, check := oasetup.IntegrationMachineRoot, integrationMachineCheck
	oasetup.IntegrationMachineRoot = func() string { return root }
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, integrationMachineCheck = machine, check })
	dir := filepath.Join(root, "oa-drafts-integration")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oa-drafts-integration.exe"), []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(local, "Programs", "Drafts", "Drafts.exe")
	panel := `{"name":"drafts","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},` +
		`"agent_host":{"program":"Programs/Drafts/Drafts.exe","signer":"authenticode-dn-sha256:` +
		"3274e033ec485fa437c2dd32dece1ff2e0239de186821285781ddc0f748ba7c8" + `"}}`
	if err := os.WriteFile(filepath.Join(dir, "oa-drafts-integration"+integrationPanelManifestSuffix), []byte(panel), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := realIntegrationDeclaredHost(context.Background(), "drafts"); ok {
		t.Fatalf("a user-writable manifest declared %s as the host (wanted none for %s)", got.Program, host)
	}
}
