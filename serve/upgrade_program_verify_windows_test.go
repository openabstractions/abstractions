package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestVerifyInstalledUpgradeProgramsRequiresThisRuntimePair(t *testing.T) {
	const console = "openabstractions.exe"
	const optional = "inventoryd.exe"
	const absent = "modelhostd.exe"
	testDigest := func(body string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))) }
	programs := map[string]string{
		console: testDigest("new console"), windowlessName: testDigest("new supervisor"),
		optional: testDigest("new inventory"), absent: testDigest("new model host"),
	}
	earlier := upgradeProgramOrigins{
		console: {testDigest("old console"): {}}, optional: {testDigest("earlier inventory"): {}},
	}
	for _, test := range []struct{ label, console, inventory, refused string }{
		{"exact runtime and optional predecessor", "new console", "earlier inventory", ""},
		{"exact runtime and current optional file", "new console", "new inventory", ""},
		{"missing required file", "", "new inventory", console},
		{"old required file", "old console", "new inventory", console},
		{"wrong optional file", "new console", "unproved inventory", optional},
	} {
		t.Run(test.label, func(t *testing.T) {
			root := t.TempDir()
			tools := filepath.Join(root, "tools")
			writeAsideFile(t, filepath.Join(tools, windowlessName), "new supervisor")
			if test.console != "" {
				writeAsideFile(t, filepath.Join(tools, console), test.console)
			}
			writeAsideFile(t, filepath.Join(tools, optional), test.inventory)
			verified, err := verifyInstalledUpgradePrograms(root, "user", programs, earlier)
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) || strings.Contains(err.Error(), root) || verified != nil {
					t.Fatalf("expected a program-only refusal for %s: %v, %v", test.refused, verified, err)
				}
				return
			}
			if err != nil || len(verified) != 3 || verified[console] != programs[console] ||
				verified[windowlessName] != programs[windowlessName] || verified[optional] != testDigest(test.inventory) {
				t.Fatalf("installed program readback did not match: %v, %v", verified, err)
			}
		})
	}
}

func TestVerifyUpgradeProgramsUsesTheExactPrivateMSIArguments(t *testing.T) {
	const folder = `C:\Owned Core\.`
	programs := upgradeConsoleProgram + "=sha256:" + strings.Repeat("a", 64) +
		"|" + windowlessName + "=sha256:" + strings.Repeat("b", 64)
	for _, scope := range []string{"machine", "user"} {
		request, err := serviceArguments([]string{"verify-programs", "--" + scope, folder, "--programs", programs})
		if err != nil || request != (serviceRequest{command: "verify-programs", scope: scope, folder: folder, programs: programs}) {
			t.Fatalf("read %s verification request: %+v, %v", scope, request, err)
		}
	}
	for _, bad := range [][]string{
		{"verify-programs", "--machine", folder},
		{"verify-programs", "--machine", folder, "--programs", ""},
		{"verify-programs", "--user", "", "--programs", programs},
		{"verify-programs", "--local", folder, "--programs", programs},
	} {
		if _, err := serviceArguments(bad); err == nil {
			t.Fatalf("accepted invalid verification request %q", bad)
		}
	}
}

func TestMachineUpgradeRollbackCarriesItsProgramsAndRemovalFolder(t *testing.T) {
	const folder = `C:\Owned Core\.`
	programs := upgradeConsoleProgram + "=sha256:" + strings.Repeat("a", 64)
	for _, test := range []struct {
		args   []string
		folder string
	}{
		{args: []string{"start", "--machine", "--programs", programs}},
		{args: []string{"start", "--machine", "--folder", folder, "--programs", programs}, folder: folder},
	} {
		want := serviceRequest{command: "start", scope: "machine", folder: test.folder, programs: programs}
		if got, err := serviceArguments(test.args); err != nil || got != want {
			t.Fatalf("packaged machine rollback %q read as %+v, %v", test.args, got, err)
		}
	}
	if _, err := serviceArguments([]string{"start", "--machine", "--programs", "first", "--programs", "second"}); err == nil {
		t.Fatal("accepted two rollback program lists")
	}
}

func TestHeldUpgradeProgramChecksFreshProcessOccurrence(t *testing.T) {
	root := t.TempDir()
	toolsPath := filepath.Join(root, "tools")
	if err := os.Mkdir(toolsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	console := filepath.Join(toolsPath, upgradeConsoleProgram)
	copyTestImage(t, console)
	copyTestImage(t, filepath.Join(toolsPath, windowlessName))
	tools, release, err := holdUpgradeDirectory(toolsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	image, proof, err := openUpgradeProgramImage(tools, upgradeConsoleProgram, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	twin, twinProof, err := openUpgradeProgramImage(tools, windowlessName, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer twin.Close()
	boundary := time.Now().UnixNano()
	child := startOwnedUpgradePresenter(t, console, root, "fallback", "held")
	awaitUpgradePresenterMarker(t, root, "held.ready")
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(child.command.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	held := heldUpgradeProgram{file: image, proof: proof}
	if err := held.proveNewProcess(t.Context(), process, boundary); err != nil {
		t.Fatal(err)
	}
	if err := held.proveNewProcess(t.Context(), process, time.Now().UnixNano()); err == nil {
		t.Fatal("an existing process proved a later launch")
	}
	other := heldUpgradeProgram{file: twin, proof: twinProof}
	if twinProof.Digest != proof.Digest || other.proveNewProcess(t.Context(), process, boundary) == nil {
		t.Fatal("a byte-identical file at another name proved this process")
	}
}

func TestHoldInstalledUpgradeRuntimeKeepsBothVerifiedPrograms(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	programs := make(map[string]string)
	for _, name := range []string{upgradeConsoleProgram, windowlessName} {
		writeAsideFile(t, filepath.Join(tools, name), name)
		programs[name] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name)))
	}
	held, err := holdInstalledUpgradeRuntime(root, "user", programs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.close()
	for _, program := range []heldUpgradeProgram{held.console, held.supervisor} {
		name := filepath.Base(program.file.Name())
		if program.proof.Digest != programs[name] || program.proof.Key == "" {
			t.Fatalf("held the wrong occurrence of %s", name)
		}
		writer, err := os.OpenFile(program.file.Name(), os.O_WRONLY, 0)
		if writer != nil {
			_ = writer.Close()
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("%s is writable during its proof lifetime: %v", name, err)
		}
	}
}

func TestRollbackWithoutAnAsideStillProvesBothProgramOrigins(t *testing.T) {
	console := upgradeConsoleProgram
	supervisor := windowlessName
	current := map[string]string{
		console:    fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("new console"))),
		supervisor: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("new supervisor"))),
	}
	oldConsole := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("old console")))
	oldSupervisor := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("old supervisor")))
	earlier := upgradeProgramOrigins{console: {oldConsole: {}}, supervisor: {oldSupervisor: {}}}
	for _, row := range []struct {
		name, console, supervisor string
		want                      bool
	}{
		{"earlier pair", "old console", "old supervisor", true},
		{"current and earlier", "new console", "old supervisor", true},
		{"wrong name", "old supervisor", "old supervisor", false},
		{"wrong supervisor", "old console", "different supervisor", false},
		{"missing supervisor", "old console", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			x := newUpgradeLibraryExclusion(t)
			root := t.TempDir()
			tools := filepath.Join(root, "tools")
			writeAsideFile(t, filepath.Join(tools, console), row.console)
			if row.supervisor != "" {
				writeAsideFile(t, filepath.Join(tools, supervisor), row.supervisor)
			}
			caller := holderFor(41)
			x.alive[caller.PID] = true
			if err := x.env.begin("user", []string{root}, caller); err != nil {
				t.Fatal(err)
			}
			var held *heldUpgradeRuntime
			prepare := func(*upgradeExclusion) error {
				var err error
				held, err = holdInstalledUpgradeRuntime(root, "user", current, earlier)
				return err
			}
			_, released, err := settleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, caller, true, nil, prepare)
			if held != nil {
				t.Cleanup(held.close)
			}
			if (err == nil) != row.want || (held != nil) != row.want || len(released) != 0 {
				t.Fatalf("expected start preparation=%t, held=%t, outcome=%v, release notes=%v", row.want, held != nil, err, released)
			}
			if guard, _, err := x.env.load("user"); err != nil || guard != nil {
				t.Fatalf("the otherwise completed rollback kept its exclusion: %+v, %v", guard, err)
			}
			if _, err := os.Stat(filepath.Join(tools, upgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("start proof created an unneeded v2 staging folder: %v", err)
			}
		})
	}
}

// A standard user's per-user rollback runs under the elevated Windows Installer
// service, which this account may not open. The rollback releases the
// exclusion that installer began, then runs the ordinary activation; another
// occurrence keeps the exclusion and starts nothing. A failed activation keeps
// the release.
func TestUnprovedRollbackReleasesThenActivates(t *testing.T) {
	for _, row := range []struct {
		name    string
		release bool
		fail    error
	}{{"same installer", true, nil}, {"same installer, activation fails", true, errors.New("no runtime")}, {"other installer", false, nil}} {
		t.Run(row.name, func(t *testing.T) {
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			installer := holderFor(61)
			installer.Created = 0
			if err := x.env.begin("user", []string{folder}, installer); err != nil {
				t.Fatal(err)
			}
			caller := installer
			if !row.release {
				caller.PID = 62
			}
			activated := 0
			activate := func(context.Context) error {
				if record, _, err := x.env.load("user"); err != nil || record != nil {
					t.Fatalf("activation ran while the exclusion was held: %+v, %v", record, err)
				}
				activated++
				return row.fail
			}
			notes, _, err := releaseUnprovedUpgradeRollback(t.Context(), x.env, "user", caller, activate)
			record, _, loadErr := x.env.load("user")
			if loadErr != nil || (err == nil) != row.release || (record == nil) != row.release {
				t.Fatalf("release=%t: outcome %v, record %+v, load %v", row.release, err, record, loadErr)
			}
			if row.release != (activated == 1) {
				t.Fatalf("release=%t: activations %d", row.release, activated)
			}
			want := upgradeRollbackRestarted
			if row.fail != nil {
				want = fmt.Sprintf(upgradeRollbackNotRestarted, row.fail)
			}
			if row.release && (len(notes) == 0 || notes[len(notes)-1] != want) {
				t.Fatalf("the released rollback did not say it started OpenAbstractions: %q", notes)
			}
		})
	}
}

func TestHostRegisterRefusesMissingPackageProgramProof(t *testing.T) {
	record := recordHostRegistrationFailure
	t.Cleanup(func() { recordHostRegistrationFailure = record })
	report := 0
	recordHostRegistrationFailure = func(command string, err error) {
		if command != "register" || !strings.Contains(err.Error(), "registration was left alone") {
			t.Fatalf("unexpected registration result: %s %v", command, err)
		}
		report++
	}
	args := []string{"register", "--folder", t.TempDir(), "--programs", ""}
	if err := hostCommand(args, io.Discard, io.Discard); err == nil || report != 1 {
		t.Fatalf("the exact registrar did not report the failed package proof: %v (%d reports)", err, report)
	}
}

// A proved rollback start can refuse after Windows Installer has restored the
// earlier files. The wiring then releases the hold and runs the ordinary
// activation; with the same bytes restored, the proved start runs instead.
func TestProvedRollbackStartFallsBackOrRunsPrepared(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			report := reportRollbackNotes
			t.Cleanup(func() { reportRollbackNotes = report })
			var reported []string
			reportRollbackNotes = func(_ io.Writer, _, _ string, notes []string) { reported = append(reported, notes...) }
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			name := upgradeAsideLibraries[0]
			installed := filepath.Join(folder, "tools", name)
			writeAsideFile(t, installed, "earlier library")
			holder := holderFor(63)
			x.alive[holder.PID] = true
			if err := x.env.begin("user", []string{folder}, holder); err != nil {
				t.Fatal(err)
			}
			if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []relatedProduct{{location: folder}}); len(notes) != 0 {
				t.Fatalf("stage the exact library: %q", notes)
			}
			// Windows Installer's rollback puts the same bytes back as a new file.
			writeAsideFile(t, installed, "earlier library")
			if refused {
				x.env.proveLive = func(processIdentity) bool { return false }
			}
			prepared, activated := 0, 0
			prepare := func(*upgradeExclusion) error { prepared++; return nil }
			activate := func(context.Context) error {
				if record, _, err := x.env.load("user"); err != nil || record != nil {
					t.Fatalf("activation ran while the exclusion was held: %+v, %v", record, err)
				}
				activated++
				return nil
			}
			proved, err := startProvedUpgradeRollback(t.Context(), x.env, "user", holder, io.Discard, prepare, activate)
			if err != nil || proved == refused || (activated == 1) != refused || (prepared == 1) == refused {
				t.Fatalf("proved %t, err %v, prepared %d, activated %d, notes %q", proved, err, prepared, activated, reported)
			}
			if refused && (len(reported) == 0 || reported[len(reported)-1] != upgradeRollbackRestarted) {
				t.Fatalf("the fallback did not say it started OpenAbstractions: %q", reported)
			}
			if record, _, err := x.env.load("user"); err != nil || record != nil {
				t.Fatalf("rollback kept the exclusion: %+v, %v", record, err)
			}
		})
	}
}
