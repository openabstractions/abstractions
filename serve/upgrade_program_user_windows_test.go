package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"syscall"
	"testing"
)

func TestRemovalRollbackUsesOnlyItsRecordedFolderWithoutRegistration(t *testing.T) {
	request, err := oasetup.ServiceArguments([]string{"start", "--user", testFolder + `\.`, "0.8.0"})
	if err != nil {
		t.Fatal(err)
	}
	other := `D:\Different\OpenAbstractions`
	record := &oasetup.UpgradeExclusion{Folders: []string{testFolder, other}}
	info := func(string, string) (string, error) {
		t.Fatal("removal rollback queried unavailable MSI registration")
		return "", oasetup.ErrorUnknownProduct
	}
	folders, err := oasetup.UserUpgradeRollbackFolders(request, record, info)
	if err != nil || !slices.Equal(folders, []string{testFolder}) {
		t.Fatalf("removal rollback folders=%v err=%v", folders, err)
	}
	for _, bad := range []oasetup.ServiceRequest{
		{Folder: "relative", Version: "0.8.0"},
		{Folder: testFolder, Version: "invalid"},
		{Folder: `D:\Unrecorded\OpenAbstractions`, Version: "0.8.0"},
	} {
		if folders, err := oasetup.UserUpgradeRollbackFolders(bad, record, info); err == nil || len(folders) != 0 {
			t.Fatalf("removal rollback accepted an invalid folder: %+v %v err=%v", bad, folders, err)
		}
	}
}

func TestUserUpgradeRollbackUsesOnlyCurrentRelatedRecordedFolders(t *testing.T) {
	other := `D:\Different\OpenAbstractions`
	codeC := "{00000000-0000-0000-0000-00000000000C}"
	request := oasetup.ServiceRequest{Related: codeA + ";" + codeB + ";" + codeC}
	record := &oasetup.UpgradeExclusion{Folders: []string{testFolder, other, `D:\Unrelated\OpenAbstractions`}}
	values := map[string]map[string]string{
		codeA: {"VersionString": "0.8.0", "InstallLocation": testFolder},
		codeB: {"VersionString": "0.8.1", "InstallLocation": other + `\`},
		codeC: {"VersionString": "0.8.1", "InstallLocation": testFolder + `\`},
	}
	folders, err := oasetup.UserUpgradeRollbackFolders(request, record, fakeProductInfo(values, nil))
	if err != nil || !slices.Equal(folders, []string{testFolder, other}) {
		t.Fatalf("upgrade rollback folders=%v err=%v", folders, err)
	}
	denied := map[string]error{codeB + "/VersionString": syscall.Errno(5)}
	if folders, err := oasetup.UserUpgradeRollbackFolders(request, record, fakeProductInfo(values, denied)); err == nil || len(folders) != 0 {
		t.Fatalf("upgrade rollback accepted an unreadable registration: folders=%v err=%v", folders, err)
	}
	for _, location := range []string{"", "relative", `D:\Unrecorded\OpenAbstractions`} {
		values[codeB]["InstallLocation"] = location
		if folders, err := oasetup.UserUpgradeRollbackFolders(request, record, fakeProductInfo(values, nil)); err == nil || len(folders) != 0 {
			t.Fatalf("upgrade rollback used unproved registration %+v: folders=%v err=%v", location, folders, err)
		}
	}
}
