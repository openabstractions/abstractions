//go:build oa_identitytest && linux

package userpackage

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// testHome points HOME at a disposable folder under the person's home and
// makes the account count as having OpenAbstractions.
func testHome(t *testing.T) string {
	t.Helper()
	real, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(real, "oa-userpackage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	saved := coreInstalled
	coreInstalled = func() bool { return true }
	t.Cleanup(func() { coreInstalled = saved })
	return home
}

// TestLinuxSleepingHelper is the helper program the install tests run: a
// copy of this test program that waits until its standard input closes.
func TestLinuxSleepingHelper(t *testing.T) {
	if os.Getenv("OA_USERPACKAGE_HELPER") != "1" {
		t.Skip("runs as the installed helper only")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// packageFolder writes a package folder for helper whose program is a copy
// of this test program followed by marker.
func packageFolder(t *testing.T, helper, marker string) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), marker, helper)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range packageFiles(helper) {
		data := []byte(marker + " " + name)
		if name == helper {
			data = append(bytes.Clone(image), marker...)
		}
		if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return folder
}

// installed is an install's outcome as the tests read it.
type installed struct {
	Helper, Install string
	Fresh           bool
}

// install runs Install and reads the installed connect.json; Fresh reports
// that no record stood before.
func install(t *testing.T, folder, version, title string) (installed, error) {
	t.Helper()
	helper := filepath.Base(folder)
	_, before := programfiles.ReadInstallRecord(filepath.Join(integrationsFolder(), helper))
	path, err := Install(folder, version, title)
	if err != nil {
		return installed{}, err
	}
	r := readRecordOf(t, helper)
	return installed{Helper: path, Install: r.Install, Fresh: !before}, nil
}

func readRecordOf(t *testing.T, helper string) programfiles.InstallRecord {
	t.Helper()
	r, ok := programfiles.ReadInstallRecord(filepath.Join(integrationsFolder(), helper))
	if !ok {
		t.Fatalf("no connect.json for %s", helper)
	}
	return r
}

// TestLinuxPackageInstallExchangesWhileHelperRuns: an update exchanges the
// helper's folder while the old helper runs. The running helper keeps the
// file it started from, the path holds the new helper with the modes the
// install sets, and connect.json keeps its install id and records the new
// version.
func TestLinuxPackageInstallExchangesWhileHelperRuns(t *testing.T) {
	testHome(t)
	const helper = "oa-test-integration"
	first, err := install(t, packageFolder(t, helper, "one"), "0.9.1", "")
	if err != nil || !first.Fresh {
		t.Fatalf("first install: %+v, %v", first, err)
	}
	if first.Helper != filepath.Join(os.Getenv("HOME"), ".local/lib/openabstractions/integrations", helper, helper) {
		t.Fatalf("installed helper at %s", first.Helper)
	}
	running := exec.Command(first.Helper, "-test.run=^TestLinuxSleepingHelper$")
	running.Env = append(os.Environ(), "OA_USERPACKAGE_HELPER=1")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	pid := running.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL); _, _ = running.Process.Wait() })

	second, err := install(t, packageFolder(t, helper, "two"), "0.9.2", "")
	if err != nil || second.Fresh || second.Install != first.Install {
		t.Fatalf("update: %+v, %v; first install id %s", second, err, first.Install)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the running helper ended during the update: %v", err)
	}
	if exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe")); err != nil || !strings.HasSuffix(exe, " (deleted)") {
		t.Fatalf("the running helper runs %q (%v), want the removed old file", exe, err)
	}
	image, err := os.ReadFile(second.Helper)
	if err != nil || !bytes.HasSuffix(image, []byte("two")) {
		t.Fatalf("the path holds the old helper: %v", err)
	}
	folder := filepath.Dir(second.Helper)
	for name, want := range map[string]os.FileMode{helper: 0o755, helper + documents[1]: 0o644, programfiles.InstallRecordFile: 0o644, ".": 0o755} {
		info, err := os.Stat(filepath.Join(folder, name))
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v %v, want mode %o", name, info.Mode(), err, want)
		}
	}
	if r := readRecordOf(t, helper); r.Version != "0.9.2" || r.Install != first.Install || r.Program != second.Helper {
		t.Fatalf("connect.json after the update: %+v", r)
	}
	staging, _ := os.ReadDir(filepath.Join(filepath.Dir(integrationsFolder()), "staging"))
	for _, e := range staging {
		if e.Name() != helper+".lock" {
			t.Fatalf("staging keeps %s after the update", e.Name())
		}
	}
	if err := Uninstall(helper); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the helper's folder stays after uninstall: %v", err)
	}
}

// TestLinuxPackageInstallRefusesOlderVersion: a package older than the
// installed one is refused and changes nothing; the same version repairs.
func TestLinuxPackageInstallRefusesOlderVersion(t *testing.T) {
	testHome(t)
	const helper = "oa-test-integration"
	installed, err := install(t, packageFolder(t, helper, "new"), "0.9.2", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, older := range []string{"0.9.1", "0.9.2-preview.4"} {
		if _, err := Install(packageFolder(t, helper, "old"), older, ""); !errors.Is(err, ErrOlderVersion) {
			t.Fatalf("installing %s over 0.9.2: %v, want refused as older", older, err)
		}
	}
	if image, _ := os.ReadFile(installed.Helper); !bytes.HasSuffix(image, []byte("new")) {
		t.Fatal("a refused older package changed the helper")
	}
	repair, err := install(t, packageFolder(t, helper, "repair"), "0.9.2", "")
	if err != nil || repair.Install != installed.Install {
		t.Fatalf("repair at the same version: %+v, %v", repair, err)
	}
	saved := coreInstalled
	coreInstalled = func() bool { return false }
	defer func() { coreInstalled = saved }()
	if _, err := install(t, packageFolder(t, helper, "x"), "0.9.3", "OpenAbstractions for Test"); !errors.Is(err, ErrNoOpenAbstractions) ||
		!strings.Contains(err.Error(), "OpenAbstractions for Test needs OpenAbstractions 0.9.3, which is not installed") {
		t.Fatalf("install without OpenAbstractions: %v", err)
	}
}

// TestLinuxPackageInstallRefusesAMissingSignedFile: a package without one of
// its documents or signatures installs nothing.
func TestLinuxPackageInstallRefusesAMissingSignedFile(t *testing.T) {
	testHome(t)
	const helper = "oa-test-integration"
	for _, name := range packageFiles(helper)[1:] {
		folder := packageFolder(t, helper, "x")
		if err := os.Remove(filepath.Join(folder, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := Install(folder, "0.9.1", ""); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("a package without %s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(integrationsFolder(), helper)); err == nil {
			t.Fatalf("a package without %s was installed", name)
		}
	}
}

// TestLinuxPreviewCopyHandsOverToPackage: a preview's copy of the helper in
// <config>/agent-integrations, with its signature, documents and the
// integration's shipped manifest beside it, takes the installed package's
// exact files while it runs. The manifest file the preview wrote stays.
func TestLinuxPreviewCopyHandsOverToPackage(t *testing.T) {
	testHome(t)
	const helper = "oa-test-integration"
	previews := filepath.Join(os.Getenv("HOME"), ".config", "OpenAbstractions", "setup", "agent-integrations")
	saved := previewCopies
	previewCopies = func() string { return previews }
	t.Cleanup(func() { previewCopies = saved })
	preview := packageFolder(t, helper, "preview")
	if err := os.MkdirAll(previews, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range packageFiles(helper) {
		data, err := os.ReadFile(filepath.Join(preview, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(previews, name), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := filepath.Join(previews, helper+".manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"label":"preview"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(filepath.Join(previews, helper), "-test.run=^TestLinuxSleepingHelper$")
	running.Env = append(os.Environ(), "OA_USERPACKAGE_HELPER=1")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	pid := running.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL); _, _ = running.Process.Wait() })

	installed, err := install(t, packageFolder(t, helper, "package"), "0.9.1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range packageFiles(helper) {
		want, _ := os.ReadFile(filepath.Join(filepath.Dir(installed.Helper), name))
		got, err := os.ReadFile(filepath.Join(previews, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("the preview copy's %s differs from the package's: %v", name, err)
		}
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the running preview copy ended: %v", err)
	}
	if raw, err := os.ReadFile(manifest); err != nil || string(raw) != `{"label":"preview"}` {
		t.Fatalf("the preview's manifest file changed: %q %v", raw, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(previews, ".oa-package-*")); len(leftovers) != 0 {
		t.Fatalf("staged files stay beside the preview copy: %v", leftovers)
	}
	// The copy's old file still runs under the name the package now holds.
	exited, runs, err := releases.CopyExits(t.Context(), filepath.Join(previews, helper))
	if err != nil || !runs || exited == nil {
		t.Fatalf("CopyExits of the replaced preview copy: running %v, exited %v, %v", runs, exited, err)
	}
	stdin.Close()
	select {
	case <-exited:
	case <-t.Context().Done():
		t.Fatal("CopyExits never saw the preview copy end")
	}
	if _, runs, err := releases.CopyExits(t.Context(), filepath.Join(previews, helper)); err != nil || runs {
		t.Fatalf("CopyExits after the copy ended: running %v, %v", runs, err)
	}
}

// TestLinuxSamePackageInstallsWaitForEachOther: an install of a helper waits
// while another install of the same helper holds its staging, and the other
// install's staged folder stays until that install ends.
func TestLinuxSamePackageInstallsWaitForEachOther(t *testing.T) {
	testHome(t)
	const helper = "oa-test-integration"
	root := integrationsFolder()
	staging, release, err := stagingFolder(root, helper)
	if err != nil {
		t.Fatal(err)
	}
	running := filepath.Join(staging, helper+"-running")
	if err := os.Mkdir(running, 0o700); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	stagingLockWait = func() { close(waiting) }
	t.Cleanup(func() { stagingLockWait = nil })
	done := make(chan error, 1)
	folder := packageFolder(t, helper, "second")
	go func() {
		_, err := Install(folder, "0.9.1", "")
		done <- err
	}()
	select {
	case <-waiting:
	case <-t.Context().Done():
		t.Fatal("the second install never reached the staging lock")
	}
	select {
	case err := <-done:
		t.Fatalf("the second install ran while the first held the staging: %v", err)
	default:
	}
	if _, err := os.Stat(running); err != nil {
		t.Fatalf("the running install's staged folder went away: %v", err)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal("the second install did not finish after the first ended")
	}
	if _, err := os.Stat(filepath.Join(root, helper, helper)); err != nil {
		t.Fatalf("the second install placed no helper: %v", err)
	}
}
