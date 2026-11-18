package main

import (
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// writeUninstallEntries makes uninstall entries under a test path that
// stands in for Windows' list of installed programs.
func writeUninstallEntries(t *testing.T, entries map[string]uninstallEntry) {
	t.Helper()
	path := fmt.Sprintf(`Software\OpenAbstractions reset test %d %s`, os.Getpid(), t.Name())
	for name, entry := range entries {
		key, _, err := registry.CreateKey(registry.CURRENT_USER, path+`\`+name, registry.SET_VALUE)
		if err != nil {
			t.Fatal(err)
		}
		for value, text := range entry.values {
			if err := key.SetStringValue(value, text); err != nil {
				t.Fatal(err)
			}
		}
		if entry.setup {
			if err := key.SetStringsValue("BundleUpgradeCode", []string{setupBundleUpgradeCode}); err != nil {
				t.Fatal(err)
			}
		}
		if entry.hidden {
			if err := key.SetDWordValue("SystemComponent", 1); err != nil {
				t.Fatal(err)
			}
		}
		key.Close()
	}
	t.Cleanup(func() {
		for name := range entries {
			if err := registry.DeleteKey(registry.CURRENT_USER, path+`\`+name); err != nil {
				t.Error(err)
			}
		}
		if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil {
			t.Error(err)
		}
	})
	saved := factoryResetUninstallPath
	factoryResetUninstallPath = path
	t.Cleanup(func() { factoryResetUninstallPath = saved })
}

type uninstallEntry struct {
	values        map[string]string
	hidden, setup bool
}

// The Setup entries a 0.8.0 per-user upgrade and a 0.9.0 or later machine
// install leave, both hidden from Settings.
var leftSetupEntries = map[string]uninstallEntry{
	"setup-0.8.0": {hidden: true, setup: true, values: map[string]string{"DisplayName": "OpenAbstractions Setup", "DisplayVersion": "0.8.0", "Publisher": "OpenAbstractions",
		"QuietUninstallString": `"C:\example\OpenAbstractions-Setup-0.8.0.exe" /uninstall /quiet`}},
	"setup-0.9.1": {hidden: true, setup: true, values: map[string]string{"DisplayName": "OpenAbstractions Setup", "DisplayVersion": "0.9.1", "Publisher": "OpenAbstractions",
		"QuietUninstallString": `"C:\example\OpenAbstractions-Setup-0.9.1.exe" /uninstall /quiet`}},
}

// An upgrade left Setup entries Windows hides from Settings, a hidden
// product and a visible product. The reset names each one with the way to
// remove it, both when the account is idle and when a program still holds it.
func TestFactoryResetNamesWhatStillBlocksIt(t *testing.T) {
	entries := map[string]uninstallEntry{
		"visible": {values: map[string]string{"DisplayName": "OpenAbstractions", "DisplayVersion": "0.9.1", "Publisher": "Open Abstractions"}},
		"hidden": {hidden: true, values: map[string]string{"DisplayName": "OpenAbstractions Engine", "DisplayVersion": "0.8.0",
			"QuietUninstallString": `"C:\example\engine.exe" /uninstall /quiet`}},
		"other": {values: map[string]string{"DisplayName": "Another program", "DisplayVersion": "3"}},
	}
	for name, entry := range leftSetupEntries {
		entries[name] = entry
	}
	writeUninstallEntries(t, entries)

	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			r, paths := resetFixture(t)
			resetWrite(t, paths[0], "saved")
			if busy {
				release, err := oasetup.ResetGuard(t.Context(), r, true)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			err := factoryResetCommandWithRoots([]string{"--apply"}, io.Discard, func(bool) (oasetup.ResetRoots, error) { return r, nil })
			if err == nil {
				t.Fatal("the reset ran over installed products")
			}
			for _, want := range []string{
				"OpenAbstractions 0.9.1: uninstall it in Settings > Apps > Installed apps.",
				`OpenAbstractions Engine 0.8.0: Windows hides it in Settings. Run in PowerShell: & "C:\example\engine.exe" /uninstall /quiet`,
				`OpenAbstractions Setup 0.8.0 is left in Windows' list of installed programs and holds no program. To remove it, run in PowerShell: & "C:\example\OpenAbstractions-Setup-0.8.0.exe" /uninstall /quiet`,
				`OpenAbstractions Setup 0.9.1 is left in Windows' list of installed programs and holds no program. To remove it, run in PowerShell: & "C:\example\OpenAbstractions-Setup-0.9.1.exe" /uninstall /quiet`,
			} {
				if strings.Count(err.Error(), want) != 1 {
					t.Errorf("the refusal does not say once %q:\n%v", want, err)
				}
			}
			if strings.Contains(err.Error(), "Another program") {
				t.Errorf("the refusal names an unrelated program:\n%v", err)
			}
			resetRead(t, paths[0], "saved")
		})
	}
}

// After the person removed the visible OpenAbstractions, the hidden Setup
// entries of 0.8.0 and 0.9.1 hold no program. The reset runs and names each
// entry with the command that removes it.
func TestFactoryResetRunsWithOnlySetupEntriesLeft(t *testing.T) {
	writeUninstallEntries(t, leftSetupEntries)
	saved := factoryResetRunning
	factoryResetRunning = func() ([]string, error) { return nil, nil }
	t.Cleanup(func() { factoryResetRunning = saved })
	r, paths := resetFixture(t)
	resetWrite(t, paths[0], "saved")
	var out strings.Builder
	if err := factoryResetCommandWithRoots([]string{"--apply"}, &out, func(bool) (oasetup.ResetRoots, error) { return r, nil }); err != nil {
		t.Fatalf("the reset refused with only Setup entries left: %v", err)
	}
	for _, version := range []string{"0.8.0", "0.9.1"} {
		want := `OpenAbstractions Setup ` + version + ` is left in Windows' list of installed programs and holds no program. To remove it, run in PowerShell: & "C:\example\OpenAbstractions-Setup-` + version + `.exe" /uninstall /quiet`
		if strings.Count(out.String(), want) != 1 {
			t.Errorf("the reset does not say once %q:\n%s", want, out.String())
		}
	}
}
