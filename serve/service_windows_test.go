package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestServiceUpgradeInstalledChainArguments(t *testing.T) {
	token := strings.Repeat("a", 32)
	r, err := oasetup.ServiceArguments([]string{"begin-upgrade", "--machine", "--installed", "--chain", token})
	if err != nil || !r.Installed || r.Scope != "machine" || r.Chain != token {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = oasetup.ServiceArguments([]string{"begin-upgrade", "--machine", machineFolder, "--related", oasetup.CoreUpgradeCode, "--chain", ""})
	if err != nil || r.Chain != "" || r.Installed {
		t.Fatalf("bare MSI %+v %v", r, err)
	}
	for _, args := range [][]string{
		{"begin-upgrade", "--user", "--installed", "--chain", token},
		{"begin-upgrade", "--machine", "--installed", "--chain", ""},
		{"begin-upgrade", "--machine", "--installed", "--chain", "untrusted"},
	} {
		if _, err := oasetup.ServiceArguments(args); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
}

func TestServiceRemoveLoginArgumentsAndDiagnosticScope(t *testing.T) {
	r, err := oasetup.ServiceArguments([]string{"remove-login", "--user", `C:\prior tools\.`})
	if err != nil || r.Command != "remove-login" || r.Folder != `C:\prior tools\.` || r.Scope != "user" {
		t.Fatalf("%+v %v", r, err)
	}
	if command, scope := oasetup.InstallerAction(r); command != "remove-login --user" || scope != "user" {
		t.Fatalf("%s %s", command, scope)
	}
	for _, args := range [][]string{{"remove-login"}, {"remove-login", "--machine", `C:\tools`}, {"remove-login", "--user", ""}, {"remove-login", "--user", `C:\tools`, "extra"}} {
		if _, err := oasetup.ServiceArguments(args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestServiceRemoveLoginAfterPayloadRemovalPreservesForeign(t *testing.T) {
	// No files or installation exist at this path. Commit cleanup uses only the
	// prior fixed commands and injected registry values, never a live selector.
	folder := `C:\removed installation\tools`
	runtime, _ := oasetup.RuntimeLogonCommand(filepath.Join(folder, oasetup.WindowlessName), "serve supervisor")
	values := map[string]oasetup.LogonValue{oasetup.RuntimeLogonName: runtime, oasetup.PresenterLogonName: {Kind: registry.SZ, Data: []byte("foreign")}}
	removed := 0
	err := oasetup.RemoveWindowsLogon(context.Background(), folder+`\.`, func(name string) (oasetup.LogonValue, bool, error) { v, ok := values[name]; return v, ok, nil }, func(name string) error { removed++; delete(values, name); return nil })
	if err == nil || removed != 1 || len(values) != 1 {
		t.Fatalf("err=%v removed=%d values=%v", err, removed, values)
	}
}

func TestServiceRemoveLoginRefusesInvalidFolderAndChangedValue(t *testing.T) {
	for _, folder := range []string{"", `relative`, `C:tools`, `\\server\share\tools`, `C:\tools\..\other`, `C:/tools`} {
		err := oasetup.RemoveWindowsLogon(context.Background(), folder, func(string) (oasetup.LogonValue, bool, error) {
			t.Fatal("invalid folder read registry")
			return oasetup.LogonValue{}, false, nil
		}, func(string) error { t.Fatal("invalid folder deleted registry"); return nil })
		if err == nil {
			t.Fatal(folder)
		}
	}
	folder := `C:\prior\tools`
	value, _ := oasetup.RuntimeLogonCommand(filepath.Join(folder, oasetup.WindowlessName), "serve supervisor")
	reads := 0
	err := oasetup.RemoveWindowsLogon(context.Background(), folder, func(name string) (oasetup.LogonValue, bool, error) {
		if name != oasetup.RuntimeLogonName {
			return oasetup.LogonValue{}, false, nil
		}
		reads++
		if reads > 1 {
			return oasetup.LogonValue{Kind: registry.SZ, Data: []byte("changed")}, true, nil
		}
		return value, true, nil
	}, func(string) error { t.Fatal("changed value deleted"); return nil })
	if err == nil {
		t.Fatal("changed input accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := oasetup.RemoveWindowsLogon(ctx, folder, func(string) (oasetup.LogonValue, bool, error) {
		t.Fatal("canceled read")
		return oasetup.LogonValue{}, false, nil
	}, func(string) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
