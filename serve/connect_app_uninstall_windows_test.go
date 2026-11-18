//go:build windows

package main

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// An uninstall takes the app's entry out first and Windows Installer then
// removes the helper's folder. A start check in between leaves the settings
// as they are; after the transaction the app's settings are repaired only
// when the helper is still installed, as after an upgrade.
func TestStartCheckLeavesSettingsAloneDuringAnInstallerTransaction(t *testing.T) {
	saved := installerExecuteMutex
	installerExecuteMutex = fmt.Sprintf(`Local\oa-uninstall-test-%d`, time.Now().UnixNano())
	t.Cleanup(func() { installerExecuteMutex = saved })
	run, host, stand := connectAppRun(t, "")
	stand.settings = stand.helper
	rechecked := make(chan struct{}, 1)
	run.d.integrationRecheck = func() { rechecked <- struct{}{} }
	tx := beginInstallerTransaction(t)
	stand.settings = ""
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 0 {
		t.Fatalf("the start check wrote the entry back during the uninstall: %d updates", stand.updates)
	}
	// Another discovery pass during the transaction adds no second wait.
	run.d.integrationUpdateWaitsMu.Lock()
	first := run.d.integrationUpdateWaits["oa-codex-integration"]
	run.d.integrationUpdateWaitsMu.Unlock()
	if first == nil {
		t.Fatal("the start check waits for no end of the transaction")
	}
	mutex := installerExecuteMutex
	installerExecuteMutex = mutex + "-free" // a second look would find no installer and repair the settings
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	installerExecuteMutex = mutex
	run.d.integrationUpdateWaitsMu.Lock()
	second := run.d.integrationUpdateWaits["oa-codex-integration"]
	run.d.integrationUpdateWaitsMu.Unlock()
	if second != first || stand.updates != 0 {
		t.Fatalf("a second check during the transaction changed the wait or the settings: %d updates", stand.updates)
	}
	if !host.checkedOnce("oa-codex-integration", "during") {
		t.Fatal("the second check during the transaction keeps the app from being checked after it")
	}
	host.forgetCheck("oa-codex-integration")
	select {
	case <-rechecked:
		t.Fatal("the app was checked again while the transaction still ran")
	default:
	}
	tx.end()
	select {
	case <-rechecked:
	case <-testWait(t):
		t.Fatal("nothing asked for another check after the transaction ended")
	}
	if !host.checkedOnce("oa-codex-integration", "after") {
		t.Fatal("the app is not checked again after the transaction")
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 1 || stand.settings != stand.helper {
		t.Fatalf("the settings were not repaired after the transaction: %d updates, settings %q", stand.updates, stand.settings)
	}
}

// A start check that waits for an installer that breaks off runs again: it
// reads the app before it changes anything.
func TestStartCheckLooksAgainAfterAnAbandonedTransaction(t *testing.T) {
	run, _ := newIntegrationRun(t)
	rechecked := make(chan struct{}, 1)
	run.d.integrationRecheck = func() { rechecked <- struct{}{} }
	wait := make(chan error, 1)
	run.d.holdDuringInstallerTransaction(run.ctx, "comfyui", "", wait)
	wait <- errInstallerAbandoned
	select {
	case <-rechecked:
	case <-testWait(t):
		t.Fatal("nothing asked for another check after the installer broke off")
	}
}

// When a start check opened the app's wait and discovery then saw its
// integration folder missing, an installer that breaks off asks for no new
// pass: nobody knows what it left, and the registration stays.
func TestBrokenOffInstallerKeepsTheRegistrationDiscoverySawMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &applicationDirectory{}
		rechecked := 0
		d.integrationRecheck = func() { rechecked++ }
		wait := make(chan error, 1)
		d.holdDuringInstallerTransaction(t.Context(), "comfyui", "", wait)
		d.holdDuringInstallerTransaction(t.Context(), "comfyui", `C:\integrations\comfyui`, wait)
		wait <- errInstallerAbandoned
		synctest.Wait()
		if rechecked != 0 {
			t.Fatal("a broken-off installer asked for a pass that may remove the registration")
		}
		if d.integrationUpdateWaiting("comfyui") {
			t.Fatal("the wait outlived the installer")
		}
	})
}
