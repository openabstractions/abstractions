package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	corebootstrap "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"

	identity "github.com/openabstractions/abstraction-identity"
)

type preparedUpgradeStart struct {
	run     func(context.Context) error
	release func()
}

func startAfterUpgradeRollback(ctx context.Context, request serviceRequest, output io.Writer,
	prepare func(*upgradeExclusion, map[string]string, upgradeProgramOrigins) (preparedUpgradeStart, error)) error {
	holder, err := installerIdentity()
	if err != nil {
		return errors.New("the installer occurrence settling the rollback could not be verified")
	}
	env := systemExclusionEnv()
	if holder.Created <= 0 {
		notes, releaseNotes, err := releaseUnprovedUpgradeRollback(ctx, env, request.scope, holder, activateRestoredRuntime)
		reportUpgradeAside(output, request.scope, "service start --"+request.scope, notes)
		for _, note := range releaseNotes {
			if err := printPresenterStatus(output, note); err != nil {
				log.Printf("service start --%s: rollback note not shown: %v", request.scope, err)
			}
		}
		return err
	}
	var start preparedUpgradeStart
	prepareHeld := func(record *upgradeExclusion) error {
		programs, err := parseUpgradePackagePrograms(request.programs)
		if err != nil {
			return err
		}
		earlier, err := currentUpgradePredecessorPrograms()
		if err != nil {
			return err
		}
		start, err = prepare(record, programs, withRestorablePrograms(request.scope, earlier))
		return err
	}
	proved, err := startProvedUpgradeRollback(ctx, env, request.scope, holder, output, prepareHeld, activateRestoredRuntime)
	if start.release != nil {
		defer start.release()
	}
	if err != nil || !proved {
		return err
	}
	if start.run == nil {
		return printPresenterStatus(output, "OpenAbstractions was not started. No upgrade exclusion remains.")
	}
	if !env.proveLive(holder) {
		return errors.New("OpenAbstractions was not started: the installer occurrence could not be verified")
	}
	return start.run(ctx)
}

// startProvedUpgradeRollback settles a proved rollback before its start. When
// the proved start refuses, Windows Installer has already restored the earlier
// files: the hold is released and activate starts the restored runtime. proved
// reports whether the caller still runs its prepared start.
func startProvedUpgradeRollback(ctx context.Context, env exclusionEnv, scope string, holder processIdentity, output io.Writer,
	prepareHeld func(*upgradeExclusion) error, activate func(context.Context) error) (proved bool, err error) {
	notes, releaseNotes, err := settleUpgradeAsideBeforeRelease(ctx, env, scope, true, holder, true, nil, prepareHeld)
	reportRollbackNotes(output, scope, "service start --"+scope, notes)
	for _, note := range releaseNotes {
		_ = printPresenterStatus(output, note)
	}
	if err != nil {
		log.Printf("service start --%s: proved rollback start refused: %v", scope, err)
		return false, startRestoredAfterRefusedRollback(ctx, env, scope, holder, output, activate)
	}
	if len(releaseNotes) != 0 {
		return false, printPresenterStatus(output, "OpenAbstractions was not started. No upgrade exclusion remains.")
	}
	return true, nil
}

var reportRollbackNotes = reportUpgradeAside

// upgradeRollbackRestarted and upgradeRollbackNotRestarted are the
// installer-actions notes of a rollback whose Windows Installer parent this
// account may not open. A standard user's per-user rollback runs under the
// elevated Windows Installer service.
const (
	upgradeRollbackRestarted    = "OpenAbstractions was started again after the failed upgrade."
	upgradeRollbackNotRestarted = "OpenAbstractions was not started after the failed upgrade: %v. No upgrade exclusion remains."
)

// activateRestoredRuntime starts this account's installed runtime through the
// ordinary activation, which refuses an elevated caller and any held upgrade
// exclusion. A selection from the environment or of another account starts
// nothing.
var activateRestoredRuntime = func(ctx context.Context) error {
	selection, err := bootstrap.SelectInstalled(ctx)
	if err != nil {
		return err
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if selection.EndpointFromEnvironment || selection.Server.Principal.Kind != "windows" || selection.Server.Principal.SID != u.User.Sid.String() {
		return errors.New("the installed selection is an endpoint override or another account's installation")
	}
	return corebootstrap.ActivateInstalled(ctx, selection)
}

// releaseUnprovedUpgradeRollback releases the exclusion of a rollback whose
// installer has no creation time, with the same admitted-installer match that
// end-upgrade uses for that installer at commit. After the release, activate
// starts the restored installation's runtime; a failed release starts nothing.
func releaseUnprovedUpgradeRollback(ctx context.Context, env exclusionEnv, scope string, holder processIdentity,
	activate func(context.Context) error) (notes, releaseNotes []string, err error) {
	notes, releaseNotes, err = settleUpgradeAsideBeforeRelease(ctx, env, scope, true, holder, true, nil, nil)
	if err != nil {
		return notes, releaseNotes, fmt.Errorf("OpenAbstractions was not started: %w", err)
	}
	if err := activate(ctx); err != nil {
		log.Printf("service start --%s: activation after the failed upgrade: %v", scope, err)
		return append(notes, fmt.Sprintf(upgradeRollbackNotRestarted, err)), releaseNotes, nil
	}
	return append(notes, upgradeRollbackRestarted), releaseNotes, nil
}

func upgradeRollbackFolders(request serviceRequest, record *upgradeExclusion) ([]string, error) {
	if request.folder == "" {
		return record.Folders, nil
	}
	folder, err := userInstallFolder(request.folder)
	if err != nil || !containsFolder(record.Folders, folder) {
		return nil, errors.New("the installer folder is outside the verified upgrade folders")
	}
	return []string{folder}, nil
}

type heldUpgradeProgram struct {
	file  *os.File
	proof upgradeProgramEntry
}

type heldUpgradeRuntime struct {
	tools      *os.File
	console    heldUpgradeProgram
	supervisor heldUpgradeProgram
	release    func()
}

func holdInstalledUpgradeRuntime(folder, scope string, programs map[string]string, earlier upgradeProgramOrigins) (*heldUpgradeRuntime, error) {
	root, err := userInstallFolder(folder)
	if err != nil {
		return nil, errors.New("the installed core folder could not be verified")
	}
	tools, release, err := holdUpgradeDirectory(filepath.Join(root, "tools"))
	if err != nil {
		return nil, errors.New("the installed tools folder could not be verified")
	}
	console, err := requireHeldUpgradeProgram(tools, upgradeConsoleProgram, scope, programs, earlier)
	if err != nil {
		release()
		return nil, err
	}
	supervisor, err := requireHeldUpgradeProgram(tools, windowlessName, scope, programs, earlier)
	if err != nil {
		_ = console.file.Close()
		release()
		return nil, err
	}
	return &heldUpgradeRuntime{tools: tools, console: console, supervisor: supervisor, release: release}, nil
}

func requireHeldUpgradeProgram(tools *os.File, name, scope string, programs map[string]string, earlier upgradeProgramOrigins) (heldUpgradeProgram, error) {
	held, proof, err := openUpgradeProgramImage(tools, name, scope, false)
	if err != nil {
		return heldUpgradeProgram{}, fmt.Errorf("%s could not be verified", name)
	}
	_, predecessor := earlier[name][proof.Digest]
	if programs[name] != proof.Digest && !predecessor {
		_ = held.Close()
		return heldUpgradeProgram{}, fmt.Errorf("%s did not match its core MSI program proof", name)
	}
	return heldUpgradeProgram{file: held, proof: proof}, nil
}

func (p *heldUpgradeRuntime) holdPresenter(scope string, programs map[string]string, earlier upgradeProgramOrigins) (heldUpgradeProgram, error) {
	held, proof, err := openUpgradeProgramImage(p.tools, presenterImage, scope, false)
	if errors.Is(err, fs.ErrNotExist) {
		return heldUpgradeProgram{}, nil
	}
	if err != nil {
		return heldUpgradeProgram{}, errors.New("the installed Presenter could not be verified")
	}
	_, predecessor := earlier[presenterImage][proof.Digest]
	if programs[presenterImage] != proof.Digest && !predecessor {
		_ = held.Close()
		return heldUpgradeProgram{}, errors.New("the installed Presenter did not match its core MSI program proof")
	}
	return heldUpgradeProgram{file: held, proof: proof}, nil
}

func launchHeldUpgradePresenter(ctx context.Context, presenter heldUpgradeProgram, output io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if installedPresenterAlive() {
		return printPresenterStatus(output, "the desktop already has a Presenter claim")
	}
	process, _, err := launchThroughUpgradeShell(ctx, presenter, time.Now().UnixNano(), presenterArguments)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return printPresenterStatus(output, "proved the verified Presenter process")
}

func launchThroughUpgradeShell(ctx context.Context, program heldUpgradeProgram, boundary int64, args ...string) (windows.Handle, uint32, error) {
	var frame shellFrame
	shell, err := openSameAccountDesktopShell(&frame, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: the account's unelevated desktop shell could not be verified", errNoShell)
	}
	defer windows.CloseHandle(shell)
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	image := program.file.Name()
	if err := launchThroughShell(image, filepath.Dir(image), args...); err != nil {
		return 0, 0, errors.New("the verified program could not be dispatched to this account")
	}
	process, pid, err := program.waitForNewChild(ctx, frame.pid, boundary)
	if err != nil {
		return 0, 0, err
	}
	if err := proveUpgradeDesktopProcess(process); err != nil {
		return 0, 0, errors.Join(err, windows.CloseHandle(process))
	}
	return process, pid, nil
}

func serviceStartInstalled(ctx context.Context, request serviceRequest, output io.Writer) error {
	programs, err := parseUpgradePackagePrograms(request.programs)
	if err != nil {
		return err
	}
	earlier, err := currentUpgradePredecessorPrograms()
	if err != nil {
		return err
	}
	if request.scope == "user" {
		if err := startGuard(); err != nil {
			return err
		}
		runtime, err := prepareUserUpgradeRuntime(request.folder, programs, earlier, false)
		if err != nil {
			return err
		}
		defer runtime.close()
		return runtime.start(ctx, output)
	}
	held, err := holdInstalledUpgradeRuntime(request.folder, request.scope, programs, nil)
	if err != nil {
		return err
	}
	defer held.close()
	chosen, err := bootstrap.SelectInstalled(ctx)
	if err != nil || chosen.EndpointFromEnvironment || !samePrograms(chosen.Server.Program, held.console.file.Name()) {
		return errors.New("the installed core differs from the selected runtime")
	}
	presenter, err := held.holdPresenter(request.scope, programs, earlier)
	if err != nil {
		return err
	}
	if presenter.file == nil {
		return printPresenterStatus(output, "this installation has no Presenter")
	}
	defer presenter.file.Close()
	if err := systemExclusionEnv().refusal(held.console.file.Name()); err != nil {
		return errors.New("an upgrade still holds the installed runtime")
	}
	return launchHeldUpgradePresenter(ctx, presenter, output)
}

func proveUpgradeDesktopProcess(process windows.Handle) error {
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return errors.New("the installed program's desktop account could not be verified")
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return errors.New("the installed program's desktop account could not be read")
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !windows.EqualSid(user.User.Sid, self.User.Sid) {
		return errors.New("the installed program is running in a different account")
	}
	var session, current, size uint32
	err = windows.GetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4, &size)
	if err != nil || size != 4 || session == 0 || windows.ProcessIdToSessionId(uint32(os.Getpid()), &current) != nil || session != current {
		return errors.New("the installed program is outside this desktop session")
	}
	if err := requireUnelevatedShell(token, windows.GetTokenInformation); err != nil {
		return errors.New("the installed program's unelevated desktop token could not be verified")
	}
	return nil
}

func (p *heldUpgradeRuntime) close() {
	_ = p.supervisor.file.Close()
	_ = p.console.file.Close()
	p.release()
}

// The caller captures the start boundary after taking the file and directory
// holds. A process from before that boundary could have loaded earlier bytes
// at the same path. It cannot prove a launch under the current hold.
func (p heldUpgradeProgram) proveNewProcess(ctx context.Context, process windows.Handle, startBoundary int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if startBoundary <= 0 {
		return errors.New("program start boundary is unavailable")
	}
	key, err := fileid.FileKeyOf(p.file)
	if err != nil || key != p.proof.Key {
		return errors.New("the installed program hold was lost")
	}
	created, err := handleCreated(process)
	if err != nil || created < startBoundary {
		return errors.New("the running program was not created during its held proof")
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(process, 0, &buffer[0], &size); err != nil {
		return errors.New("the running program image could not be verified")
	}
	image, err := fileid.Resolve(ctx, fileid.Self, windows.UTF16ToString(buffer[:size]), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil || image.Links() != 1 || image.Key() != p.proof.Key {
		return errors.New("the running program did not match the held occurrence")
	}
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return errors.New("the verified program process already ended")
	}
	return ctx.Err()
}

func (p heldUpgradeProgram) pinNewProcess(ctx context.Context, pid uint32, startBoundary int64) (windows.Handle, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return 0, errors.New("the installed program process could not be opened")
	}
	if err := p.proveNewProcess(ctx, process, startBoundary); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(process))
	}
	return process, nil
}

// The caller retains the kernel process for this parent throughout the wait.
// A snapshot name alone only selects a candidate for the held-image check.
func (p heldUpgradeProgram) waitForNewChild(ctx context.Context, parent uint32, startBoundary int64) (windows.Handle, uint32, error) {
	const censusInterval = 50 * time.Millisecond
	name := filepath.Base(p.file.Name())
	for ctx.Err() == nil {
		rows, err := upgradeProcessSnapshot()
		if err != nil {
			return 0, 0, errors.New("the installed program's child could not be observed")
		}
		for _, row := range rows {
			if row.parent != parent || !identity.SamePathName(row.Name, name) {
				continue
			}
			if handle, err := p.pinNewProcess(ctx, row.PID, startBoundary); err == nil {
				return handle, row.PID, nil
			}
		}
		sleepContext(ctx, censusInterval)
	}
	return 0, 0, fmt.Errorf("%s did not prove a running child during the update", name)
}

// startRestoredAfterRefusedRollback runs after Windows Installer has restored
// the earlier files and the proved start refused. It releases the hold as an
// unproved rollback does, then starts the restored runtime through activate.
func startRestoredAfterRefusedRollback(ctx context.Context, env exclusionEnv, scope string, holder processIdentity, output io.Writer,
	activate func(context.Context) error) error {
	notes, releaseNotes, err := releaseUnprovedUpgradeRollback(ctx, env, scope, holder, activate)
	reportRollbackNotes(output, scope, "service start --"+scope, notes)
	for _, note := range releaseNotes {
		if err := printPresenterStatus(output, note); err != nil {
			log.Printf("service start --%s: rollback note not shown: %v", scope, err)
		}
	}
	return err
}
