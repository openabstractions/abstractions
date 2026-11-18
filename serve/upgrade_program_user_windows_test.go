package main

import (
	"slices"
	"syscall"
	"testing"
)

func TestRemovalRollbackUsesOnlyItsRecordedFolderWithoutRegistration(t *testing.T) {
	request, err := serviceArguments([]string{"start", "--user", testFolder + `\.`, "0.8.0"})
	if err != nil {
		t.Fatal(err)
	}
	other := `D:\Different\OpenAbstractions`
	record := &upgradeExclusion{Folders: []string{testFolder, other}}
	info := func(string, string) (string, error) {
		t.Fatal("removal rollback queried unavailable MSI registration")
		return "", errorUnknownProduct
	}
	folders, err := userUpgradeRollbackFolders(request, record, info)
	if err != nil || !slices.Equal(folders, []string{testFolder}) {
		t.Fatalf("removal rollback folders=%v err=%v", folders, err)
	}
	for _, bad := range []serviceRequest{
		{folder: "relative", version: "0.8.0"},
		{folder: testFolder, version: "invalid"},
		{folder: `D:\Unrecorded\OpenAbstractions`, version: "0.8.0"},
	} {
		if folders, err := userUpgradeRollbackFolders(bad, record, info); err == nil || len(folders) != 0 {
			t.Fatalf("removal rollback accepted an invalid folder: %+v %v err=%v", bad, folders, err)
		}
	}
}

func TestUserUpgradeRollbackUsesOnlyCurrentRelatedRecordedFolders(t *testing.T) {
	other := `D:\Different\OpenAbstractions`
	codeC := "{00000000-0000-0000-0000-00000000000C}"
	request := serviceRequest{related: codeA + ";" + codeB + ";" + codeC}
	record := &upgradeExclusion{Folders: []string{testFolder, other, `D:\Unrelated\OpenAbstractions`}}
	values := map[string]map[string]string{
		codeA: {"VersionString": "0.8.0", "InstallLocation": testFolder},
		codeB: {"VersionString": "0.8.1", "InstallLocation": other + `\`},
		codeC: {"VersionString": "0.8.1", "InstallLocation": testFolder + `\`},
	}
	folders, err := userUpgradeRollbackFolders(request, record, fakeProductInfo(values, nil))
	if err != nil || !slices.Equal(folders, []string{testFolder, other}) {
		t.Fatalf("upgrade rollback folders=%v err=%v", folders, err)
	}
	denied := map[string]error{codeB + "/VersionString": syscall.Errno(5)}
	if folders, err := userUpgradeRollbackFolders(request, record, fakeProductInfo(values, denied)); err == nil || len(folders) != 0 {
		t.Fatalf("upgrade rollback accepted an unreadable registration: folders=%v err=%v", folders, err)
	}
	for _, location := range []string{"", "relative", `D:\Unrecorded\OpenAbstractions`} {
		values[codeB]["InstallLocation"] = location
		if folders, err := userUpgradeRollbackFolders(request, record, fakeProductInfo(values, nil)); err == nil || len(folders) != 0 {
			t.Fatalf("upgrade rollback used unproved registration %+v: folders=%v err=%v", location, folders, err)
		}
	}
}
