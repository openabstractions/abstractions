package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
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
		console: testDigest("new console"), oasetup.WindowlessName: testDigest("new supervisor"),
		optional: testDigest("new inventory"), absent: testDigest("new model host"),
	}
	earlier := oasetup.UpgradeProgramOrigins{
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
			writeAsideFile(t, filepath.Join(tools, oasetup.WindowlessName), "new supervisor")
			if test.console != "" {
				writeAsideFile(t, filepath.Join(tools, console), test.console)
			}
			writeAsideFile(t, filepath.Join(tools, optional), test.inventory)
			verified, err := oasetup.VerifyInstalledUpgradePrograms(root, "user", programs, earlier)
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) || strings.Contains(err.Error(), root) || verified != nil {
					t.Fatalf("expected a program-only refusal for %s: %v, %v", test.refused, verified, err)
				}
				return
			}
			if err != nil || len(verified) != 3 || verified[console] != programs[console] ||
				verified[oasetup.WindowlessName] != programs[oasetup.WindowlessName] || verified[optional] != testDigest(test.inventory) {
				t.Fatalf("installed program readback did not match: %v, %v", verified, err)
			}
		})
	}
}

func TestVerifyUpgradeProgramsUsesTheExactPrivateMSIArguments(t *testing.T) {
	const folder = `C:\Owned Core\.`
	programs := oasetup.UpgradeConsoleProgram + "=sha256:" + strings.Repeat("a", 64) +
		"|" + oasetup.WindowlessName + "=sha256:" + strings.Repeat("b", 64)
	for _, scope := range []string{"machine", "user"} {
		request, err := oasetup.ServiceArguments([]string{"verify-programs", "--" + scope, folder, "--programs", programs})
		if err != nil || request != (oasetup.ServiceRequest{Command: "verify-programs", Scope: scope, Folder: folder, Programs: programs}) {
			t.Fatalf("read %s verification request: %+v, %v", scope, request, err)
		}
	}
	for _, bad := range [][]string{
		{"verify-programs", "--machine", folder},
		{"verify-programs", "--machine", folder, "--programs", ""},
		{"verify-programs", "--user", "", "--programs", programs},
		{"verify-programs", "--local", folder, "--programs", programs},
	} {
		if _, err := oasetup.ServiceArguments(bad); err == nil {
			t.Fatalf("accepted invalid verification request %q", bad)
		}
	}
}

func TestMachineUpgradeRollbackCarriesItsProgramsAndRemovalFolder(t *testing.T) {
	const folder = `C:\Owned Core\.`
	programs := oasetup.UpgradeConsoleProgram + "=sha256:" + strings.Repeat("a", 64)
	for _, test := range []struct {
		args   []string
		folder string
	}{
		{args: []string{"start", "--machine", "--programs", programs}},
		{args: []string{"start", "--machine", "--folder", folder, "--programs", programs}, folder: folder},
	} {
		want := oasetup.ServiceRequest{Command: "start", Scope: "machine", Folder: test.folder, Programs: programs}
		if got, err := oasetup.ServiceArguments(test.args); err != nil || got != want {
			t.Fatalf("packaged machine rollback %q read as %+v, %v", test.args, got, err)
		}
	}
	if _, err := oasetup.ServiceArguments([]string{"start", "--machine", "--programs", "first", "--programs", "second"}); err == nil {
		t.Fatal("accepted two rollback program lists")
	}
}

func TestHeldUpgradeProgramChecksFreshProcessOccurrence(t *testing.T) {
	root := t.TempDir()
	toolsPath := filepath.Join(root, "tools")
	if err := os.Mkdir(toolsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	console := filepath.Join(toolsPath, oasetup.UpgradeConsoleProgram)
	copyTestImage(t, console)
	copyTestImage(t, filepath.Join(toolsPath, oasetup.WindowlessName))
	tools, release, err := oasetup.HoldUpgradeDirectory(toolsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	image, proof, err := oasetup.OpenUpgradeProgramImage(tools, oasetup.UpgradeConsoleProgram, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	twin, twinProof, err := oasetup.OpenUpgradeProgramImage(tools, oasetup.WindowlessName, "user", false)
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
	held := oasetup.HeldUpgradeProgram{File: image, Proof: proof}
	if err := held.ProveNewProcess(t.Context(), process, boundary); err != nil {
		t.Fatal(err)
	}
	if err := held.ProveNewProcess(t.Context(), process, time.Now().UnixNano()); err == nil {
		t.Fatal("an existing process proved a later launch")
	}
	other := oasetup.HeldUpgradeProgram{File: twin, Proof: twinProof}
	if twinProof.Digest != proof.Digest || other.ProveNewProcess(t.Context(), process, boundary) == nil {
		t.Fatal("a byte-identical file at another name proved this process")
	}
}

func TestHoldInstalledUpgradeRuntimeKeepsBothVerifiedPrograms(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	programs := make(map[string]string)
	for _, name := range []string{oasetup.UpgradeConsoleProgram, oasetup.WindowlessName} {
		writeAsideFile(t, filepath.Join(tools, name), name)
		programs[name] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name)))
	}
	held, err := oasetup.HoldInstalledUpgradeRuntime(root, "user", programs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	for _, program := range []oasetup.HeldUpgradeProgram{held.Console, held.Supervisor} {
		name := filepath.Base(program.File.Name())
		if program.Proof.Digest != programs[name] || program.Proof.Key == "" {
			t.Fatalf("held the wrong occurrence of %s", name)
		}
		writer, err := os.OpenFile(program.File.Name(), os.O_WRONLY, 0)
		if writer != nil {
			_ = writer.Close()
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("%s is writable during its proof lifetime: %v", name, err)
		}
	}
}

func TestRollbackWithoutAnAsideStillProvesBothProgramOrigins(t *testing.T) {
	console := oasetup.UpgradeConsoleProgram
	supervisor := oasetup.WindowlessName
	current := map[string]string{
		console:    fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("new console"))),
		supervisor: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("new supervisor"))),
	}
	oldConsole := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("old console")))
	oldSupervisor := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("old supervisor")))
	earlier := oasetup.UpgradeProgramOrigins{console: {oldConsole: {}}, supervisor: {oldSupervisor: {}}}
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
			if err := x.env.Begin("user", []string{root}, caller); err != nil {
				t.Fatal(err)
			}
			var held *oasetup.HeldUpgradeRuntime
			prepare := func(*oasetup.UpgradeExclusion) error {
				var err error
				held, err = oasetup.HoldInstalledUpgradeRuntime(root, "user", current, earlier)
				return err
			}
			_, released, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, caller, true, nil, prepare)
			if held != nil {
				t.Cleanup(held.Close)
			}
			if (err == nil) != row.want || (held != nil) != row.want || len(released) != 0 {
				t.Fatalf("expected start preparation=%t, held=%t, outcome=%v, release notes=%v", row.want, held != nil, err, released)
			}
			if guard, _, err := x.env.Load("user"); err != nil || guard != nil {
				t.Fatalf("the otherwise completed rollback kept its exclusion: %+v, %v", guard, err)
			}
			if _, err := os.Stat(filepath.Join(tools, oasetup.UpgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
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
			if err := x.env.Begin("user", []string{folder}, installer); err != nil {
				t.Fatal(err)
			}
			caller := installer
			if !row.release {
				caller.PID = 62
			}
			activated := 0
			activate := func(context.Context) error {
				if record, _, err := x.env.Load("user"); err != nil || record != nil {
					t.Fatalf("activation ran while the exclusion was held: %+v, %v", record, err)
				}
				activated++
				return row.fail
			}
			notes, _, err := oasetup.ReleaseUnprovedUpgradeRollback(t.Context(), x.env, "user", caller, activate)
			record, _, loadErr := x.env.Load("user")
			if loadErr != nil || (err == nil) != row.release || (record == nil) != row.release {
				t.Fatalf("release=%t: outcome %v, record %+v, load %v", row.release, err, record, loadErr)
			}
			if row.release != (activated == 1) {
				t.Fatalf("release=%t: activations %d", row.release, activated)
			}
			want := oasetup.UpgradeRollbackRestarted
			if row.fail != nil {
				want = fmt.Sprintf(oasetup.UpgradeRollbackNotRestarted, row.fail)
			}
			if row.release && (len(notes) == 0 || notes[len(notes)-1] != want) {
				t.Fatalf("the released rollback did not say it started OpenAbstractions: %q", notes)
			}
		})
	}
}

// A machine rollback runs as SYSTEM. After the release it starts the
// registered supervisor services of the folders the exclusion recorded, and a
// failed start is written as the rollback's reason.
func TestMachineRollbackStartsTheRecordedFoldersServices(t *testing.T) {
	for _, fail := range []error{nil, errors.New("the service did not start")} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			x := newTestExclusion(t)
			folder := t.TempDir()
			installer := holderFor(64)
			installer.Created = 0
			if err := x.env.Begin("machine", []string{folder}, installer); err != nil {
				t.Fatal(err)
			}
			start := oasetup.StartRestoredMachineServices
			t.Cleanup(func() { oasetup.StartRestoredMachineServices = start })
			var started []string
			oasetup.StartRestoredMachineServices = func(_ context.Context, folders []string) error {
				if record, _, err := x.env.Load("machine"); err != nil || record != nil {
					t.Fatalf("services started while the exclusion was held: %+v, %v", record, err)
				}
				started = folders
				return fail
			}
			notes, _, err := oasetup.ReleaseUnprovedUpgradeRollback(t.Context(), x.env, "machine", installer, oasetup.RestoredActivation(x.env, "machine"))
			if err != nil || len(started) != 1 || !strings.EqualFold(started[0], folder) {
				t.Fatalf("rollback %v started %q, want %q", err, started, folder)
			}
			want := oasetup.UpgradeRollbackRestarted
			if fail != nil {
				want = fmt.Sprintf(oasetup.UpgradeRollbackNotRestarted, fail)
			}
			if len(notes) == 0 || notes[len(notes)-1] != want {
				t.Fatalf("rollback notes %q, want %q", notes, want)
			}
		})
	}
}

// A rollback starts a registered service only when its image passes the
// machine's executable check; a refused image starts nothing and the refusal
// carries its reason. An instance of a person who signed out is no error.
func TestRollbackServiceStartChecksTheImage(t *testing.T) {
	image := filepath.Join(t.TempDir(), oasetup.WindowlessName)
	if err := os.WriteFile(image, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	started := 0
	start := func() error { started++; return nil }
	if err := oasetup.StartRestoredServiceImage("OpenAbstractionsHost_1", image, start); err == nil || !strings.Contains(err.Error(), "refused") || started != 0 {
		t.Fatalf("an image in a folder the account can write: %v, %d starts", err, started)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	trusted := filepath.Join(system, "cmd.exe")
	if err := oasetup.StartRestoredServiceImage("OpenAbstractionsHost_1", trusted, start); err != nil || started != 1 {
		t.Fatalf("a machine-owned image: %v, %d starts", err, started)
	}
	for _, gone := range []error{windows.ERROR_SERVICE_MARKED_FOR_DELETE, windows.ERROR_SERVICE_DOES_NOT_EXIST} {
		if err := oasetup.StartRestoredServiceImage("OpenAbstractionsHost_2", trusted, func() error { return gone }); err != nil {
			t.Fatalf("an instance of a person who signed out (%v): %v", gone, err)
		}
	}
}

func TestHostRegisterRefusesMissingPackageProgramProof(t *testing.T) {
	record := oasetup.RecordHostRegistrationFailure
	t.Cleanup(func() { oasetup.RecordHostRegistrationFailure = record })
	report := 0
	oasetup.RecordHostRegistrationFailure = func(command string, err error) {
		if command != "register" || !strings.Contains(err.Error(), "registration was left alone") {
			t.Fatalf("unexpected registration result: %s %v", command, err)
		}
		report++
	}
	args := []string{"register", "--folder", t.TempDir(), "--programs", ""}
	if err := oasetup.HostCommand(args, io.Discard, io.Discard); err == nil || report != 1 {
		t.Fatalf("the exact registrar did not report the failed package proof: %v (%d reports)", err, report)
	}
}

// A proved rollback start can refuse after Windows Installer has restored the
// earlier files. The wiring then releases the hold and runs the ordinary
// activation; with the same bytes restored, the proved start runs instead.
func TestProvedRollbackStartFallsBackOrRunsPrepared(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			report := oasetup.ReportRollbackNotes
			t.Cleanup(func() { oasetup.ReportRollbackNotes = report })
			var reported []string
			oasetup.ReportRollbackNotes = func(_ io.Writer, _, _ string, notes []string) { reported = append(reported, notes...) }
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			name := oasetup.UpgradeAsideLibraries[0]
			installed := filepath.Join(folder, "tools", name)
			writeAsideFile(t, installed, "earlier library")
			holder := holderFor(63)
			x.alive[holder.PID] = true
			if err := x.env.Begin("user", []string{folder}, holder); err != nil {
				t.Fatal(err)
			}
			if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
				t.Fatalf("stage the exact library: %q", notes)
			}
			// Windows Installer's rollback puts the same bytes back as a new file.
			writeAsideFile(t, installed, "earlier library")
			if refused {
				x.env.ProveLive = func(oasetup.ProcessIdentity) bool { return false }
			}
			prepared, activated := 0, 0
			prepare := func(*oasetup.UpgradeExclusion) error { prepared++; return nil }
			activate := func(context.Context) error {
				if record, _, err := x.env.Load("user"); err != nil || record != nil {
					t.Fatalf("activation ran while the exclusion was held: %+v, %v", record, err)
				}
				activated++
				return nil
			}
			proved, err := oasetup.StartProvedUpgradeRollback(t.Context(), x.env, "user", holder, io.Discard, prepare, activate)
			if err != nil || proved == refused || (activated == 1) != refused || (prepared == 1) == refused {
				t.Fatalf("proved %t, err %v, prepared %d, activated %d, notes %q", proved, err, prepared, activated, reported)
			}
			if refused && (len(reported) == 0 || reported[len(reported)-1] != oasetup.UpgradeRollbackRestarted) {
				t.Fatalf("the fallback did not say it started OpenAbstractions: %q", reported)
			}
			if record, _, err := x.env.Load("user"); err != nil || record != nil {
				t.Fatalf("rollback kept the exclusion: %+v, %v", record, err)
			}
		})
	}
}
