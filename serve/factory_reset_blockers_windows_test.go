package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// An upgrade left two Setup entries Windows hides from Settings, and a
// visible product. The reset names each one with the way to remove it, both
// when the account is idle and when a program still holds it.
func TestFactoryResetNamesWhatStillBlocksIt(t *testing.T) {
	path := fmt.Sprintf(`Software\OpenAbstractions reset test %d`, os.Getpid())
	entries := map[string]struct {
		values map[string]string
		hidden bool
	}{
		"visible": {values: map[string]string{"DisplayName": "OpenAbstractions", "DisplayVersion": "0.9.1", "Publisher": "Open Abstractions"}},
		"setup": {hidden: true, values: map[string]string{"DisplayName": "OpenAbstractions Setup", "DisplayVersion": "0.8.0",
			"QuietUninstallString": `"C:\example\OpenAbstractions Setup.exe" /uninstall /quiet`}},
		"other": {values: map[string]string{"DisplayName": "Another program", "DisplayVersion": "3"}},
	}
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

	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			r, paths := resetFixture(t)
			resetWrite(t, paths[0], "saved")
			if busy {
				release, err := resetGuard(t.Context(), r, true)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			err := factoryResetCommandWithRoots([]string{"--apply"}, io.Discard, func(bool) (resetRoots, error) { return r, nil })
			if err == nil {
				t.Fatal("the reset ran over installed products")
			}
			for _, want := range []string{
				"OpenAbstractions 0.9.1: uninstall it in Settings > Apps > Installed apps.",
				`OpenAbstractions Setup 0.8.0: Windows hides it in Settings. Run in PowerShell: & "C:\example\OpenAbstractions Setup.exe" /uninstall /quiet`,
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
