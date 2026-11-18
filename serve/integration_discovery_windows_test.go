//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-watch/go"
)

// integrationRun is an unsigned helper image in an integration folder under a
// temporary machine root: the folder comfyui holds comfyui.exe, whose
// manifest names comfyui.
func newIntegrationRun(t *testing.T) (*unsignedRun, string) {
	t.Helper()
	run := newUnsignedRun(t, "ComfyUI")
	root := t.TempDir()
	machine, account := oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot
	oasetup.IntegrationMachineRoot = func() string { return root }
	oasetup.IntegrationAccountRoot = func() string { return "" }
	check, placement := integrationMachineCheck, machinePlacementCheck
	// The temporary root stands for the administrator-only folder.
	integrationMachineCheck = func(string) error { return nil }
	machinePlacementCheck = func(string) error { return nil }
	mutex := installerExecuteMutex
	installerExecuteMutex = fmt.Sprintf(`Local\oa-integration-test-%d`, time.Now().UnixNano())
	t.Cleanup(func() {
		oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot, integrationMachineCheck, machinePlacementCheck = machine, account, check, placement
		installerExecuteMutex = mutex
	})
	return run, root
}

// discover makes discovery passes until one read everything it needed, as the
// passes followIntegrationDiscovery makes for one request. A test of an
// outage makes its single pass with discoverIntegrations.
func (run *selfRegisteredRun) discover(t *testing.T) {
	t.Helper()
	deadline := testWaitDeadline(t)
	for {
		run.d.discoverIntegrations(run.ctx)
		run.d.integrationUnreadMu.Lock()
		pause := run.d.integrationUnreadPause
		run.d.integrationUnreadMu.Unlock()
		if pause == 0 || pause > trustRetryMost || time.Now().Add(pause).After(deadline) {
			return
		}
		time.Sleep(pause)
	}
}

func placeIntegration(t *testing.T, run *unsignedRun, root string) string {
	t.Helper()
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	run.program = filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, run.program, "ComfyUI", false)
	return folder
}

// awaitEntry waits, within the test's deadline, until the entry's presence is want.
func awaitEntry(t *testing.T, run *unsignedRun, want bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, _, ok := run.entry(); ok == want {
			return
		}
		select {
		case <-run.ctx.Done():
			t.Fatalf("the integration entry's presence stayed %v", !want)
		case <-tick.C:
		}
	}
}

func TestIntegrationDiscoveryRegistersAnInstalledHelper(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.discover(t)
	_, f, ok := run.entry()
	if !ok || !oasetup.SamePrograms(f.Source.Program, run.program) {
		t.Fatalf("the installed helper is not registered: %v %+v", ok, f.Source)
	}
}

// A registration that answers unavailable, as while another process holds the
// permission file for a moment, asks for another pass: no folder change comes
// to start one.
func TestIntegrationDiscoveryRegistersAfterAnUnavailableAnswer(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	decide := run.d.decide
	var asked atomic.Int32
	run.d.decide = func(ctx context.Context, s rights.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationRegisterSelf && asked.Add(1) <= 2 {
			return false, errors.New("the permission file is held")
		}
		return decide(ctx, s, action, resource)
	}
	worker := watch.NewRecheck(run.ctx, 0, run.d.discoverIntegrations)
	run.d.integrationRecheck = worker.Request
	worker.Request()
	awaitEntry(t, run, true)
	if n := asked.Load(); n != 3 {
		t.Fatalf("registered after %d answers, want the third", n)
	}
}

func TestIntegrationDiscoveryFollowsTheFolderChangeSignal(t *testing.T) {
	run, parent := newIntegrationRun(t)
	// As an MSI does: the root and the integration folder arrive first, and
	// the helper is written into the folder afterwards.
	root := filepath.Join(parent, "integrations")
	oasetup.IntegrationMachineRoot = func() string { return root }
	folder := filepath.Join(root, "comfyui")
	armed := make(chan []string, 16)
	saved := integrationWatchArmed
	integrationWatchArmed = func(folders []string) {
		select {
		case armed <- folders:
		default:
		}
	}
	t.Cleanup(func() { integrationWatchArmed = saved })
	run.d.followIntegrationDiscovery(run.ctx)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	// The helper arrives only once the integration folder itself is watched.
	for watched := false; !watched; {
		select {
		case <-run.ctx.Done():
			t.Fatal("the integration folder was never watched")
		case folders := <-armed:
			watched = slices.Contains(folders, folder)
		}
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("an empty integration folder registered an app")
	}
	placeIntegration(t, run, root)
	awaitEntry(t, run, true)
}

// The installer makes its folder after discovery listed the folders and before
// the watch runs: the watch raises no signal for it.
func TestIntegrationDiscoverySeesAFolderMadeBeforeItsWatch(t *testing.T) {
	run, parent := newIntegrationRun(t)
	root := filepath.Join(parent, "integrations")
	oasetup.IntegrationMachineRoot = func() string { return root }
	saved := integrationWatch
	listed, made := make(chan struct{}), make(chan struct{})
	once := sync.OnceFunc(func() {
		close(listed)
		select {
		case <-made:
		case <-run.ctx.Done():
		}
	})
	integrationWatch = func(folders []string) (*watch.DirSource, error) {
		once()
		return saved(folders)
	}
	armed, savedArmed := make(chan []string, 16), integrationWatchArmed
	integrationWatchArmed = func(folders []string) {
		select {
		case armed <- folders:
		default:
		}
	}
	t.Cleanup(func() { integrationWatch, integrationWatchArmed = saved, savedArmed })
	run.d.followIntegrationDiscovery(run.ctx)
	select {
	case <-listed:
	case <-run.ctx.Done():
		t.Fatal("discovery listed no folder")
	}
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	close(made)
	select {
	case folders := <-armed:
		if !slices.Contains(folders, folder) {
			t.Fatalf("discovery watches %q and misses %q", folders, folder)
		}
	case <-run.ctx.Done():
		t.Fatal("discovery watched no folder")
	}
	placeIntegration(t, run, root)
	awaitEntry(t, run, true)
}

func TestIntegrationDiscoveryRemovesAnUninstalledIntegrationOnly(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	run.discover(t)
	awaitEntry(t, run, true)
	// An MSI upgrade removes the image for a moment while the folder stays.
	if err := os.Remove(run.program); err != nil {
		t.Fatal(err)
	}
	run.discover(t)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("a folder whose image is missing lost its registration")
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	run.discover(t)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an uninstalled integration stayed registered")
	}
}

func TestIntegrationDiscoveryRegistersOnlyTheAppItsFolderNames(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	if err := os.Rename(folder, filepath.Join(root, "other")); err != nil {
		t.Fatal(err)
	}
	run.discover(t)
	if _, _, ok := run.entry(); ok {
		t.Fatal("a folder named other registered the app comfyui")
	}
}

func TestIntegrationDiscoveryRefusesAnUnsignedImageInTheAccountFolder(t *testing.T) {
	run, root := newIntegrationRun(t)
	oasetup.IntegrationMachineRoot = func() string { return "" }
	oasetup.IntegrationAccountRoot = func() string { return root }
	placeIntegration(t, run, root)
	run.discover(t)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an unsigned image in the user-writable account folder registered")
	}
}

// A junction in the integrations root leads discovery nowhere: the folder it
// names registers nothing.
func TestIntegrationDiscoveryFollowsNoJunction(t *testing.T) {
	run, root := newIntegrationRun(t)
	elsewhere := t.TempDir()
	folder := placeIntegration(t, run, elsewhere)
	link := filepath.Join(root, "comfyui")
	if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, folder).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
	run.discover(t)
	if _, _, ok := run.entry(); ok {
		t.Fatal("a junction in the integrations root registered the image it leads to")
	}
}
