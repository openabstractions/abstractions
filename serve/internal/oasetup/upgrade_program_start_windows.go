package oasetup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unsafe"

	corebootstrap "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	identity "github.com/openabstractions/abstraction-identity"
)

type preparedUpgradeStart struct {
	run     func(context.Context) error
	release func()
}

func startAfterUpgradeRollback(ctx context.Context, request ServiceRequest, output io.Writer,
	prepare func(*UpgradeExclusion, map[string]string, UpgradeProgramOrigins) (preparedUpgradeStart, error)) error {
	holder, err := InstallerIdentity()
	if err != nil {
		return errors.New("the installer occurrence settling the rollback could not be verified")
	}
	env := SystemExclusionEnv()
	activate := RestoredActivation(env, request.Scope)
	if holder.Created <= 0 {
		notes, releaseNotes, err := ReleaseUnprovedUpgradeRollback(ctx, env, request.Scope, holder, activate)
		ReportUpgradeAside(output, request.Scope, "service start --"+request.Scope, notes)
		for _, note := range releaseNotes {
			if err := printPresenterStatus(output, note); err != nil {
				log.Printf("service start --%s: rollback note not shown: %v", request.Scope, err)
			}
		}
		return err
	}
	var start preparedUpgradeStart
	prepareHeld := func(record *UpgradeExclusion) error {
		programs, err := ParseUpgradePackagePrograms(request.Programs)
		if err != nil {
			return err
		}
		earlier, err := CurrentUpgradePredecessorPrograms()
		if err != nil {
			return err
		}
		start, err = prepare(record, programs, withRestorablePrograms(request.Scope, earlier))
		return err
	}
	proved, err := StartProvedUpgradeRollback(ctx, env, request.Scope, holder, output, prepareHeld, activate)
	if start.release != nil {
		defer start.release()
	}
	if err != nil || !proved {
		return err
	}
	if start.run == nil {
		return printPresenterStatus(output, "OpenAbstractions was not started. No upgrade exclusion remains.")
	}
	if !env.ProveLive(holder) {
		return errors.New("OpenAbstractions was not started: the installer occurrence could not be verified")
	}
	heldCtx, cancelHeld := heldStartContext(ctx)
	err = start.run(heldCtx)
	cancelHeld()
	if err != nil {
		log.Printf("service start --%s: the held start did not start every instance: %v; the ordinary activation starts the restored runtime", request.Scope, err)
		return activate(ctx)
	}
	return nil
}

// fallbackStartReserve is the part of the caller's budget kept back for the
// ordinary activation after a held start that fails.
const fallbackStartReserve = 20 * time.Second

// heldStartContext gives the held start the caller's budget minus the
// fallback's reserve, so an instance that hangs leaves the ordinary
// activation time to start the restored runtime. With less than twice the
// reserve left, each gets half.
func heldStartContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	left := time.Until(deadline)
	reserve := fallbackStartReserve
	if left < 2*reserve {
		reserve = left / 2
	}
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}

// StartEachUpgradeInstance runs every instance's start. An instance that
// fails writes its cause and the others still start; the result joins the
// failures.
func StartEachUpgradeInstance(ctx context.Context, label string, starts []func(context.Context) error) error {
	var failed []error
	for i, start := range starts {
		if err := start(ctx); err != nil {
			log.Printf("%s: instance %d of %d did not start: %v", label, i+1, len(starts), err)
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// StartProvedUpgradeRollback settles a proved rollback before its start. When
// the proved start refuses, Windows Installer has already restored the earlier
// files: the hold is released and activate starts the restored runtime. proved
// reports whether the caller still runs its prepared start.
func StartProvedUpgradeRollback(ctx context.Context, env ExclusionEnv, scope string, holder ProcessIdentity, output io.Writer,
	prepareHeld func(*UpgradeExclusion) error, activate func(context.Context) error) (proved bool, err error) {
	notes, releaseNotes, err := SettleUpgradeAsideBeforeRelease(ctx, env, scope, true, holder, true, nil, prepareHeld)
	ReportRollbackNotes(output, scope, "service start --"+scope, notes)
	for _, note := range releaseNotes {
		_ = printPresenterStatus(output, note)
	}
	if err != nil {
		log.Printf("service start --%s: proved rollback start refused: %v", scope, err)
		return false, startRestoredAfterRefusedRollback(ctx, env, scope, holder, output, activate)
	}
	// A note at the release is reported above and the start goes on.
	return true, nil
}

var ReportRollbackNotes = ReportUpgradeAside

// upgradeRollbackRestarted and upgradeRollbackNotRestarted are the
// installer-actions notes of a rollback whose Windows Installer parent this
// account may not open. A standard user's per-user rollback runs under the
// elevated Windows Installer service.
const (
	UpgradeRollbackRestarted    = "OpenAbstractions was started again after the failed upgrade."
	UpgradeRollbackNotRestarted = "OpenAbstractions was not started after the failed upgrade: %v. No upgrade exclusion remains."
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

// RestoredActivation is the start of the restored runtime after a rollback.
// A per-user rollback runs the account's ordinary activation. A machine
// rollback runs as SYSTEM, which has no account runtime of its own: it starts
// the registered supervisor services of the folders the exclusion record
// names. It reads those folders before the release removes the record.
func RestoredActivation(env ExclusionEnv, scope string) func(context.Context) error {
	if scope != "machine" {
		return activateRestoredRuntime
	}
	var folders []string
	record, _, err := env.Load(scope)
	if err != nil {
		log.Printf("service start --machine: the upgrade folders could not be read: %v", err)
	} else if record != nil {
		folders = slices.Clone(record.Folders)
	}
	return func(ctx context.Context) error {
		if len(folders) == 0 {
			return errors.New("no upgrade folder was recorded")
		}
		return StartRestoredMachineServices(ctx, folders)
	}
}

// StartRestoredMachineServices starts every stopped supervisor service whose
// registration names a supervisor image in one of folders. Windows Installer
// has restored the registration and the program files, and only
// administrators may change either.
var StartRestoredMachineServices = func(ctx context.Context, folders []string) error {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return errors.New("the installed supervisor services could not be read")
	}
	defer windows.CloseServiceHandle(manager)
	names, err := instances(manager, HostServiceName)
	if err != nil {
		return errors.New("the installed supervisor services could not be listed")
	}
	var failed []error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := startRestoredMachineService(manager, name, folders); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(failed...)
}

func startRestoredMachineService(manager windows.Handle, name string, folders []string) error {
	wide, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return errors.New("the service name could not be read")
	}
	handle, err := windows.OpenService(manager, wide, windows.SERVICE_QUERY_CONFIG|windows.SERVICE_QUERY_STATUS|windows.SERVICE_START)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return errors.New("the service could not be opened")
	}
	service := &mgr.Service{Name: name, Handle: handle}
	defer service.Close()
	status, err := UpgradeServiceProcess(handle)
	if err != nil {
		return errors.New("the service could not be queried")
	}
	if status.CurrentState != windows.SERVICE_STOPPED {
		return nil
	}
	config, err := service.Config()
	if err != nil || !upgradeSupervisorServiceType(config.ServiceType) {
		return errors.New("the service registration could not be verified")
	}
	for _, folder := range folders {
		image := RegisteredSupervisorImage(filepath.Join(folder, "tools"), config.BinaryPathName)
		if image == "" {
			continue
		}
		return StartRestoredServiceImage(name, filepath.Join(folder, "tools", image), func() error { return windows.StartService(handle, 0, nil) })
	}
	return errors.New("the registered supervisor is outside the upgrade folders")
}

// StartRestoredServiceImage starts the service name whose registered image
// is image, after the image passes the machine's executable check; a
// refusal is logged and returned with its reason, and nothing starts. An
// instance whose person signed out, which Windows has deleted or marked for
// deletion, is no error.
func StartRestoredServiceImage(name, image string, start func() error) error {
	if err := trustedpath.CheckExecutable(image, trustedpath.MachineOwners()); err != nil {
		log.Printf("service start --machine: the rollback did not start %s: its image was refused: %v", name, err)
		return fmt.Errorf("the service image was refused: %w", err)
	}
	err := start()
	switch {
	case err == nil, errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING):
		return nil
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST), errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE):
		log.Printf("service start --machine: %s belongs to a person who signed out; it is left stopped", name)
		return nil
	}
	return fmt.Errorf("the service did not start: %w", err)
}

// ReleaseUnprovedUpgradeRollback releases the exclusion of a rollback whose
// installer has no creation time, with the same admitted-installer match that
// end-upgrade uses for that installer at commit. After the release, activate
// starts the restored installation's runtime; a failed release starts nothing.
func ReleaseUnprovedUpgradeRollback(ctx context.Context, env ExclusionEnv, scope string, holder ProcessIdentity,
	activate func(context.Context) error) (notes, releaseNotes []string, err error) {
	notes, releaseNotes, err = SettleUpgradeAsideBeforeRelease(ctx, env, scope, true, holder, true, nil, nil)
	if err != nil {
		return notes, releaseNotes, fmt.Errorf("OpenAbstractions was not started: %w", err)
	}
	if err := activate(ctx); err != nil {
		log.Printf("service start --%s: activation after the failed upgrade: %v", scope, err)
		return append(notes, fmt.Sprintf(UpgradeRollbackNotRestarted, err)), releaseNotes, nil
	}
	return append(notes, UpgradeRollbackRestarted), releaseNotes, nil
}

func upgradeRollbackFolders(request ServiceRequest, record *UpgradeExclusion) ([]string, error) {
	if request.Folder == "" {
		return record.Folders, nil
	}
	folder, err := UserInstallFolder(request.Folder)
	if err != nil || !containsFolder(record.Folders, folder) {
		return nil, errors.New("the installer folder is outside the verified upgrade folders")
	}
	return []string{folder}, nil
}

type HeldUpgradeProgram struct {
	File  *os.File
	Proof UpgradeProgramEntry
}

type HeldUpgradeRuntime struct {
	tools      *os.File
	Console    HeldUpgradeProgram
	Supervisor HeldUpgradeProgram
	release    func()
}

func HoldInstalledUpgradeRuntime(folder, scope string, programs map[string]string, earlier UpgradeProgramOrigins) (*HeldUpgradeRuntime, error) {
	root, err := UserInstallFolder(folder)
	if err != nil {
		return nil, errors.New("the installed core folder could not be verified")
	}
	tools, release, err := HoldUpgradeDirectory(filepath.Join(root, "tools"))
	if err != nil {
		return nil, errors.New("the installed tools folder could not be verified")
	}
	console, err := RequireHeldUpgradeProgram(tools, UpgradeConsoleProgram, scope, programs, earlier)
	if err != nil {
		release()
		return nil, err
	}
	supervisor, err := RequireHeldUpgradeProgram(tools, WindowlessName, scope, programs, earlier)
	if err != nil {
		_ = console.File.Close()
		release()
		return nil, err
	}
	return &HeldUpgradeRuntime{tools: tools, Console: console, Supervisor: supervisor, release: release}, nil
}

func RequireHeldUpgradeProgram(tools *os.File, name, scope string, programs map[string]string, earlier UpgradeProgramOrigins) (HeldUpgradeProgram, error) {
	held, proof, err := OpenUpgradeProgramImage(tools, name, scope, false)
	if err != nil {
		return HeldUpgradeProgram{}, fmt.Errorf("%s could not be verified", name)
	}
	_, predecessor := earlier[name][proof.Digest]
	if programs[name] != proof.Digest && !predecessor {
		_ = held.Close()
		return HeldUpgradeProgram{}, fmt.Errorf("%s did not match its core MSI program proof", name)
	}
	return HeldUpgradeProgram{File: held, Proof: proof}, nil
}

func (p *HeldUpgradeRuntime) holdPresenter(scope string, programs map[string]string, earlier UpgradeProgramOrigins) (HeldUpgradeProgram, error) {
	held, proof, err := OpenUpgradeProgramImage(p.tools, PresenterImage, scope, false)
	if errors.Is(err, fs.ErrNotExist) {
		return HeldUpgradeProgram{}, nil
	}
	if err != nil {
		return HeldUpgradeProgram{}, errors.New("the installed Presenter could not be verified")
	}
	_, predecessor := earlier[PresenterImage][proof.Digest]
	if programs[PresenterImage] != proof.Digest && !predecessor {
		_ = held.Close()
		return HeldUpgradeProgram{}, errors.New("the installed Presenter did not match its core MSI program proof")
	}
	return HeldUpgradeProgram{File: held, Proof: proof}, nil
}

func launchHeldUpgradePresenter(ctx context.Context, presenter HeldUpgradeProgram, output io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if InstalledPresenterAlive() {
		return printPresenterStatus(output, "the desktop already has a Presenter claim")
	}
	process, _, err := launchThroughUpgradeShell(ctx, presenter, time.Now().UnixNano(), PresenterArguments)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return printPresenterStatus(output, "proved the verified Presenter process")
}

func launchThroughUpgradeShell(ctx context.Context, program HeldUpgradeProgram, boundary int64, args ...string) (windows.Handle, uint32, error) {
	var frame ShellFrame
	shell, err := openSameAccountDesktopShell(&frame, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: the account's unelevated desktop shell could not be verified", ErrNoShell)
	}
	defer windows.CloseHandle(shell)
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	image := program.File.Name()
	if err := LaunchThroughShell(image, filepath.Dir(image), args...); err != nil {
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

func serviceStartInstalled(ctx context.Context, request ServiceRequest, output io.Writer) error {
	programs, err := ParseUpgradePackagePrograms(request.Programs)
	if err != nil {
		return err
	}
	earlier, err := CurrentUpgradePredecessorPrograms()
	if err != nil {
		return err
	}
	if request.Scope == "user" {
		if err := StartGuard(); err != nil {
			return err
		}
		runtime, err := prepareUserUpgradeRuntime(request.Folder, programs, earlier, false)
		if err != nil {
			return err
		}
		defer runtime.close()
		return runtime.start(ctx, output)
	}
	held, err := HoldInstalledUpgradeRuntime(request.Folder, request.Scope, programs, nil)
	if err != nil {
		return err
	}
	defer held.Close()
	chosen, err := bootstrap.SelectInstalled(ctx)
	if err != nil || chosen.EndpointFromEnvironment || !SamePrograms(chosen.Server.Program, held.Console.File.Name()) {
		return errors.New("the installed core differs from the selected runtime")
	}
	presenter, err := held.holdPresenter(request.Scope, programs, earlier)
	if err != nil {
		return err
	}
	if presenter.File == nil {
		return printPresenterStatus(output, "this installation has no Presenter")
	}
	defer presenter.File.Close()
	if err := SystemExclusionEnv().Refusal(held.Console.File.Name()); err != nil {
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
	if err := RequireUnelevatedShell(token, windows.GetTokenInformation); err != nil {
		return errors.New("the installed program's unelevated desktop token could not be verified")
	}
	return nil
}

func (p *HeldUpgradeRuntime) Close() {
	_ = p.Supervisor.File.Close()
	_ = p.Console.File.Close()
	p.release()
}

// The caller captures the start boundary after taking the file and directory
// holds. A process from before that boundary could have loaded earlier bytes
// at the same path. It cannot prove a launch under the current hold.
func (p HeldUpgradeProgram) ProveNewProcess(ctx context.Context, process windows.Handle, startBoundary int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if startBoundary <= 0 {
		return errors.New("program start boundary is unavailable")
	}
	key, err := fileid.FileKeyOf(p.File)
	if err != nil || key != p.Proof.Key {
		return errors.New("the installed program hold was lost")
	}
	created, err := HandleCreated(process)
	if err != nil || created < startBoundary {
		return errors.New("the running program was not created during its held proof")
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(process, 0, &buffer[0], &size); err != nil {
		return errors.New("the running program image could not be verified")
	}
	image, err := fileid.Resolve(ctx, fileid.Self, windows.UTF16ToString(buffer[:size]), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil || image.Links() != 1 || image.Key() != p.Proof.Key {
		return errors.New("the running program did not match the held occurrence")
	}
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return errors.New("the verified program process already ended")
	}
	return ctx.Err()
}

func (p HeldUpgradeProgram) pinNewProcess(ctx context.Context, pid uint32, startBoundary int64) (windows.Handle, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return 0, errors.New("the installed program process could not be opened")
	}
	if err := p.ProveNewProcess(ctx, process, startBoundary); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(process))
	}
	return process, nil
}

// The caller retains the kernel process for this parent throughout the wait.
// A snapshot name alone only selects a candidate for the held-image check.
func (p HeldUpgradeProgram) waitForNewChild(ctx context.Context, parent uint32, startBoundary int64) (windows.Handle, uint32, error) {
	const censusInterval = 50 * time.Millisecond
	name := filepath.Base(p.File.Name())
	for ctx.Err() == nil {
		rows, err := UpgradeProcessSnapshot()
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
		SleepContext(ctx, censusInterval)
	}
	return 0, 0, fmt.Errorf("%s did not prove a running child during the update", name)
}

// startRestoredAfterRefusedRollback runs after Windows Installer has restored
// the earlier files and the proved start refused. It releases the hold as an
// unproved rollback does, then starts the restored runtime through activate.
func startRestoredAfterRefusedRollback(ctx context.Context, env ExclusionEnv, scope string, holder ProcessIdentity, output io.Writer,
	activate func(context.Context) error) error {
	notes, releaseNotes, err := ReleaseUnprovedUpgradeRollback(ctx, env, scope, holder, activate)
	ReportRollbackNotes(output, scope, "service start --"+scope, notes)
	for _, note := range releaseNotes {
		if err := printPresenterStatus(output, note); err != nil {
			log.Printf("service start --%s: rollback note not shown: %v", scope, err)
		}
	}
	return err
}
