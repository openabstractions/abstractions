package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
)

func TestFolderApplicationNameHoldsOnlyAnASCIIName(t *testing.T) {
	cases := []struct {
		folder string
		want   string
		ok     bool
	}{
		{"oa-claude-integration", "oa-claude-integration", true},
		{"Oa-Claude-Integration", "oa-claude-integration", true},
		{"oa-claude-integration.", "", false},
		{"oa-claude-integration ", "", false},
		{"\u212aitty", "", false}, // KELVIN SIGN folds to k
		{"\u017fhell", "", false}, // LONG S folds to s
		{"-lead", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := folderApplicationName(c.folder)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("folderApplicationName(%q) = %q, %v; want %q, %v", c.folder, got, ok, c.want, c.ok)
		}
	}
}

func TestMachineFolderNameByASCIIName(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"Oa-Claude-Integration", "\u212aitty", "\u017fhell"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	machine := oasetup.IntegrationMachineRoot
	t.Cleanup(func() { oasetup.IntegrationMachineRoot = machine })
	oasetup.IntegrationMachineRoot = func() string { return root }
	for name, want := range map[string]bool{
		"oa-claude-integration": true,
		"kitty":                 false,
		"shell":                 false,
		"other":                 false,
	} {
		if got := machineFolderName(name); got != want {
			t.Errorf("machineFolderName(%q) = %v, want %v", name, got, want)
		}
	}
	// A NUL in the root makes every read of it fail with an error other than
	// not-exist, on every platform.
	unreadable := root + "\x00"
	oasetup.IntegrationMachineRoot = func() string { return unreadable }
	if !machineFolderName("any-name") {
		t.Error("an unreadable machine root did not hold every name")
	}
}
