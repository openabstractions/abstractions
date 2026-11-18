package oasetup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-identity/placetest"
)

// Only per-user products of a listed UpgradeCode are retired, and only
// while the integration's package sits in the machine context.
func TestReplacedProductsOnlyPerUserBesideAMachinePackage(t *testing.T) {
	if got := IntegrationUpgradeCode("opencode"); got != "{5398016C-A419-5C60-8151-15896AF6A312}" {
		t.Fatalf("upgrade code %s", got)
	}
	const replaced, machine, user, other = "{8E0B8005-0E00-5720-9556-E5B984F15A96}", "{11111111-1111-1111-1111-111111111111}", "{22222222-2222-2222-2222-222222222222}", "{33333333-3333-3333-3333-333333333333}"
	const older = "{44444444-4444-4444-4444-444444444444}"
	related := func(upgrade string) ([]string, error) {
		switch upgrade {
		case IntegrationUpgradeCode("opencode"):
			return []string{machine, older}, nil
		case replaced:
			return []string{user, other}, nil
		}
		return nil, nil
	}
	info := func(context uintptr, code, property string) (string, error) {
		if property == "InstallLocation" {
			return `C:\\Users\\a\\AppData\\Local\\Programs\\OpenAbstractions\\integrations\\` + code, nil
		}
		if context == msiContextMachine && code == machine || context == msiContextUserUnmanaged && (code == user || code == older) {
			return "1", nil
		}
		return "", ErrorUnknownProduct
	}
	got, products, err := ReplacedProducts("opencode", []string{replaced}, `C:\\Program Files\\OpenAbstractions\\helper.exe`, related, info)
	if err != nil || got != machine || !slices.Equal(products, []string{older, user}) {
		t.Fatalf("%s %v %v", got, products, err)
	}
	noMachine := func(context uintptr, code, p string) (string, error) {
		if context == msiContextMachine {
			return "", errors.New("absent")
		}
		return info(context, code, p)
	}
	if _, products, _ := ReplacedProducts("opencode", []string{replaced}, "", related, noMachine); len(products) != 0 {
		t.Fatalf("retired without a machine package: %v", products)
	}
	inUse := `C:\\Users\\a\\AppData\\Local\\Programs\\OpenAbstractions\\integrations\\` + older + `\\oa-opencode-integration.exe`
	if _, products, _ := ReplacedProducts("opencode", []string{replaced}, inUse, related, info); !slices.Equal(products, []string{user}) {
		t.Fatalf("the copy holding the registered helper was retired: %v", products)
	}
}

// The quiet removal never restarts Windows and never asks to.
func TestRetireArgumentsSuppressRestart(t *testing.T) {
	got := retireArguments("{22222222-2222-2222-2222-222222222222}", "{11111111-1111-1111-1111-111111111111}")
	want := []string{"/x", "{22222222-2222-2222-2222-222222222222}", "/qn", "/norestart", "REBOOT=ReallySuppress",
		"REMOVE=ALL", "UPGRADINGPRODUCTCODE={11111111-1111-1111-1111-111111111111}", "OAKEEPMAINTENANCE=1"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
}

// The helper's package is kept when the helper is reached through a
// junction and the package's folder is named by its short name.
func TestUnderFolderAsksTheVolume(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "integration package folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(folder, "helper.exe")
	if err := os.WriteFile(helper, []byte("helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(t.TempDir(), "elsewhere")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, folder).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	if !underFolder(filepath.Join(junction, "helper.exe"), folder) {
		t.Fatal("a helper reached through a junction is outside its package")
	}
	if underFolder(folder, folder) || underFolder(filepath.Join(t.TempDir(), "helper.exe"), folder) {
		t.Fatal("the folder itself or another folder's file is inside")
	}
	if !underFolder(`\\oa-no-such-server\share\pkg\helper.exe`, `\\oa-no-such-server\share\pkg`) {
		t.Fatal("a folder on a network path, which is never asked, lets its package be removed")
	}
	short, err := placetest.ShortName(folder)
	if err != nil {
		t.Skip(err)
	}
	if !underFolder(helper, short) {
		t.Fatalf("a helper in %s is outside its short name %s", folder, short)
	}
}
