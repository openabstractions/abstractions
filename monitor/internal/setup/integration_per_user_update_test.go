package setup

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A dual package the person installed for their own account updates from
// the Panel in that account, per-user, with no administrator: the pass
// installs the pinned release with the per-user properties. A machine copy
// of the same package updates per machine.
func TestPerUserIntegrationUpdatesInThePersonsAccount(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"LOCALAPPDATA", "APPDATA", "ProgramData", "HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, home)
	}
	code := "{E850FD30-7D24-59C1-8625-AD2F515808B9}"
	catalog := Catalog{IntegrationReleases: []IntegrationRelease{
		{UpgradeCode: code, App: "claude", Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1", Machine: true},
		{UpgradeCode: code, App: "claude", Version: "0.9.1", MinCore: "0.9.1", File: "OpenAbstractions-for-Claude-0.9.1.msi", Machine: true,
			SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"},
	}}
	restoreInstalled, restoreApply, restorePerUser := installedIntegration, applyIntegrationUpdate, perUserIntegration
	t.Cleanup(func() {
		installedIntegration, applyIntegrationUpdate, perUserIntegration = restoreInstalled, restoreApply, restorePerUser
	})
	installedIntegration = func(upgrade string) (string, string, bool, error) {
		return "0.9.0", "OpenAbstractions for Claude", upgrade == code, nil
	}
	var applied []DesktopIntegration
	applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
		applied = append(applied, p)
		return nil
	}
	perUserIntegration = func(string) (bool, error) { return true, nil }
	got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || !got[0].Updated || got[0].Err != nil || len(applied) != 1 || !applied[0].PerUser {
		t.Fatalf("the per-user copy's update: %+v, installs %+v", got, applied)
	}
	if props := integrationInstallProperties(applied[0], false, false); !strings.Contains(props, "ALLUSERS=2") || !strings.Contains(props, "MSIINSTALLPERUSER=1") {
		t.Fatalf("the per-user install's properties: %s", props)
	}

	applied = nil
	standInMachineInstall(t)
	perUserIntegration = func(string) (bool, error) { return false, nil }
	got = catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || !got[0].Updated || len(applied) != 1 || applied[0].PerUser || !applied[0].Machine {
		t.Fatalf("the machine copy's update: %+v, installs %+v", got, applied)
	}
	applied = nil
	perUserIntegration = func(string) (bool, error) { return false, errors.New("Windows Installer is busy") }
	got = catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || got[0].Err == nil || got[0].Updated || len(applied) != 0 {
		t.Fatalf("an unread install context changed something: %+v, installs %+v", got, applied)
	}
}
