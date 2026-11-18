package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An administrator's integration in the machine integrations folder holds
// its folder's name, signed or not, while it passes the machine-owners
// check. A per-account program with other bytes that claims the name is
// refused, and a folder that carries one of our names holds nothing without
// a vouch.
func TestAdminInstalledThirdPartyIntegrationHoldsItsName(t *testing.T) {
	root := t.TempDir()
	account := t.TempDir()
	savedRoot, savedCheck := oasetup.IntegrationMachineRoot, machinePlacementCheck
	t.Cleanup(func() {
		oasetup.IntegrationMachineRoot, machinePlacementCheck = savedRoot, savedCheck
	})
	oasetup.IntegrationMachineRoot = func() string { return root }
	machinePlacementCheck = func(program string) error {
		if strings.HasPrefix(program, root+string(filepath.Separator)) {
			return nil
		}
		return os.ErrPermission
	}
	place := func(dir, folder, file string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, folder), 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, folder, file)
		if err := os.WriteFile(path, []byte(folder), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	admin := place(root, "acme-notes", "acme-notes.exe")
	impostor := place(account, "acme-notes", "acme-notes.exe")
	ours := place(root, "oa-claude-integration", "oa-claude-integration.exe")

	d := &applicationDirectory{imageTrust: func(context.Context, string, *oasetup.HeldApplicationManifest) error {
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("no vouch"))
	}}
	ctx := context.Background()
	if err := d.protectedNameAdmits(ctx, nil, admin, "acme-notes"); err != nil {
		t.Fatalf("the administrator's integration did not hold its folder name: %v", err)
	}
	if err := d.protectedNameAdmits(ctx, nil, impostor, "acme-notes"); !errors.Is(err, errProtectedNameUntrusted) {
		t.Fatalf("a per-account program took an administrator's integration name: %v", err)
	}
	if err := d.storedProtectedNameBinds(ctx, nil, applicationV3ManifestFile{Source: applicationV3Source{Program: impostor}}, "acme-notes"); !errors.Is(err, errStoredNameUntrusted) {
		t.Fatalf("a stored per-account registration of the name bound: %v", err)
	}
	if err := d.protectedNameAdmits(ctx, nil, ours, "oa-claude-integration"); !errors.Is(err, errProtectedNameUntrusted) {
		t.Fatalf("a machine folder carrying one of our names held it without a vouch: %v", err)
	}
	machinePlacementCheck = func(string) error { return os.ErrPermission }
	if err := d.protectedNameAdmits(ctx, nil, admin, "acme-notes"); !errors.Is(err, errProtectedNameUntrusted) {
		t.Fatalf("an image that no longer passes the machine-owners check held the name: %v", err)
	}
}
