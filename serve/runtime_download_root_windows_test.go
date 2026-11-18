//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

func TestConfiguredDownloadExecutorRefusesLinkedAcceptanceEntry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "explicit jobs")
	acceptance := filepath.Join(root, "acceptance")
	for _, path := range []string{root, acceptance} {
		if err := privatedir.Make(path); err != nil {
			t.Fatal(err)
		}
	}
	target := t.TempDir()
	link := filepath.Join(acceptance, "requests")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %v (%s)", err, out)
	}
	options := runtimeFlags{jobRoot: root, executeDownloads: true}
	executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) { t.Error(err) })
	if executor != nil || err == nil || err.Error() != "OpenAbstractions couldn't check this jobs folder: "+link {
		t.Fatalf("configured linked acceptance entry, executor %v, error %v", executor, err)
	}
	if _, found, err := readDownloadProviderPin(root); err != nil || found {
		t.Fatalf("provider binding after refusal, found %t, error %v", found, err)
	}
	contents, err := os.ReadDir(target)
	if err != nil || len(contents) != 0 {
		t.Fatalf("junction target after refusal, entries %v, error %v", contents, err)
	}
}

func TestConfiguredDownloadExecutorChecksAcceptanceFileAccess(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner := user.User.Sid.String()
	for _, tc := range []struct {
		name, location, ace string
		otherWriter         bool
	}{
		{"group writer", "acceptance/profile.json", "(A;;0x2;;;BU)", true},
		{"AppContainer writer", "acceptance/requests/record.json", "(A;;0x4;;;S-1-15-2-1)", true},
		{"read-only group", "acceptance/requests/ordinary.txt", "(A;;FR;;;BU)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "explicit jobs")
			for _, name := range []string{"", "acceptance", "acceptance/requests"} {
				if err := privatedir.Make(filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, tc.location)
			if err := os.WriteFile(path, []byte("inert journal fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + owner + ")(A;;FA;;;SY)" + tc.ace)
			if err != nil {
				t.Fatal(err)
			}
			dacl, _, err := sd.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
				t.Fatal(err)
			}
			access, err := layout.Inspect(path)
			if err != nil || slices.Contains(access.Writers, layout.Other) != tc.otherWriter ||
				!tc.otherWriter && !slices.Contains(access.Readers, layout.Other) {
				t.Fatalf("fixture did not have the requested access: %+v, %v", access, err)
			}
			const security = windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION
			beforeACL, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, security)
			if err != nil {
				t.Fatal(err)
			}
			before := observeDownloadRootFixture(t, root)

			options := runtimeFlags{jobRoot: root, executeDownloads: true}
			executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) { t.Error(err) })
			if tc.otherWriter {
				want := "OpenAbstractions can't run downloads from this jobs folder because another account or a sandboxed app can change it: " + path
				if executor != nil || err == nil || err.Error() != want {
					t.Fatalf("configured acceptance file with another writer: %v, %v", executor, err)
				}
			} else {
				if err != nil || executor == nil {
					t.Fatalf("configured acceptance file with another reader: %v, %v", executor, err)
				}
				if _, found, err := readDownloadProviderPin(root); err != nil || !found {
					t.Fatalf("provider binding was not pinned after validation: %v", err)
				}
			}

			afterACL, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, security)
			if err != nil || afterACL.String() != beforeACL.String() {
				t.Fatalf("configuration changed the existing acceptance file's access: %v", err)
			}
			after := observeDownloadRootFixture(t, root)
			if tc.otherWriter && len(after) != len(before) {
				t.Fatalf("refusal changed the layout: before %d entries, after %d", len(before), len(after))
			}
			for name, original := range before {
				current, found := after[name]
				if !found {
					t.Errorf("configuration removed the existing entry %q", name)
					continue
				}
				sameFile := os.SameFile(original.info, current.info)
				sameMode := original.info.Mode() == current.info.Mode()
				sameData := original.data == current.data
				sameTime := original.info.ModTime().Equal(current.info.ModTime())
				checkTime := tc.otherWriter || name == path
				if !sameFile || !sameMode || !sameData || checkTime && !sameTime {
					t.Errorf("configuration changed %q (same file=%t, mode=%t, data=%t, modification time=%t, time checked=%t)",
						name, sameFile, sameMode, sameData, sameTime, checkTime)
				}
			}
		})
	}
}
