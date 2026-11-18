package setup

import (
	"context"
	"strings"
	"testing"
)

// An update replaces a package only with one of the installed copy's
// publisher, and a package the person removed gets no update.
func TestPackageUpdateTakesTheInstalledPublisherAndLeavesARemovedOne(t *testing.T) {
	restoreInstalledSigner, restoreCopySigner, restoreRunning := installedPackageSigner, installedCopySigner, runningSigner
	t.Cleanup(func() {
		installedPackageSigner, installedCopySigner, runningSigner = restoreInstalledSigner, restoreCopySigner, restoreRunning
	})
	signer := func(subject string) func(string) (string, bool) {
		return func(string) (string, bool) { return subject, subject != "" }
	}
	runningSigner = func() (string, bool) { return "Preview", true }
	p := DesktopIntegration{Title: "OpenAbstractions for OpenCode", UpgradeCode: "{8E0B8005-0E00-5720-9556-E5B984F15A96}"}
	for _, c := range []struct {
		installed, candidate string
		admitted             bool
	}{
		{"Publisher", "Publisher", true},
		{"Publisher", "Other", false},
		{"Publisher", "", false},
		{"", "", true},
		{"", "Preview", true},
		{"", "Other", false},
	} {
		installedPackageSigner = signer(c.installed)
		installedCopySigner = signer(c.candidate)
		if err := updateSignerAdmits(p, "package.msi"); (err == nil) != c.admitted {
			t.Errorf("installed by %q, package by %q: %v", c.installed, c.candidate, err)
		}
	}

	code := "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
	catalog := Catalog{IntegrationReleases: []IntegrationRelease{{UpgradeCode: code, App: "opencode", Version: "0.9.1", MinCore: "0.9.1",
		Machine: true, File: "OpenAbstractions-for-OpenCode-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096,
		ProductCode: "{11111111-2222-3333-4444-555555555555}"}}}
	restoreInstalled, restoreApply := installedIntegration, applyIntegrationUpdate
	t.Cleanup(func() { installedIntegration, applyIntegrationUpdate = restoreInstalled, restoreApply })
	installedIntegration = func(string) (string, string, bool, error) { return "", "", false, nil }
	tried := 0
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error { tried++; return nil }
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 0 || tried != 0 {
		t.Fatalf("a removed package was updated: %+v, %d installs", got, tried)
	}
}
