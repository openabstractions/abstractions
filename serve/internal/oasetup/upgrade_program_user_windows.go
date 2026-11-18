package oasetup

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"
)

type heldUserUpgradeRuntime struct {
	runtime   *HeldUpgradeRuntime
	presenter HeldUpgradeProgram
}

func serviceStartUser(ctx context.Context, request ServiceRequest, output io.Writer) error {
	return startAfterUpgradeRollback(ctx, request, output, func(record *UpgradeExclusion, programs map[string]string,
		earlier UpgradeProgramOrigins) (preparedUpgradeStart, error) {
		folders, err := UserUpgradeRollbackFolders(request, record, MsiProductInfo)
		if err != nil {
			return preparedUpgradeStart{}, err
		}
		if err := StartGuard(); err != nil {
			return preparedUpgradeStart{}, err
		}
		var held []heldUserUpgradeRuntime
		release := func() {
			for _, runtime := range held {
				runtime.close()
			}
		}
		for _, folder := range folders {
			runtime, err := prepareUserUpgradeRuntime(folder, programs, earlier, true)
			if err != nil {
				release()
				return preparedUpgradeStart{}, err
			}
			held = append(held, runtime)
		}
		return preparedUpgradeStart{release: release, run: func(ctx context.Context) error {
			starts := make([]func(context.Context) error, 0, len(held))
			for _, runtime := range held {
				starts = append(starts, func(ctx context.Context) error { return runtime.start(ctx, output) })
			}
			return StartEachUpgradeInstance(ctx, "service start --user", starts)
		}}, nil
	})
}

func UserUpgradeRollbackFolders(request ServiceRequest, record *UpgradeExclusion, info ProductInfoFunc) ([]string, error) {
	if request.Folder != "" {
		if !productVersionPattern.MatchString(request.Version) {
			return nil, errors.New("the removing per-user core version could not be verified")
		}
		return upgradeRollbackFolders(request, record)
	}
	products, err := RelatedProducts(request.Related, info)
	if err != nil {
		return nil, errors.New("the related per-user cores could not be verified")
	}
	var folders []string
	for _, product := range products {
		folder, err := UserInstallFolder(product.Location)
		if err != nil || !containsFolder(record.Folders, folder) {
			return nil, errors.New("a related per-user core is outside the verified upgrade folders")
		}
		if !containsFolder(folders, folder) {
			folders = append(folders, folder)
		}
	}
	return folders, nil
}

func prepareUserUpgradeRuntime(folder string, programs map[string]string, earlier UpgradeProgramOrigins, rollback bool) (heldUserUpgradeRuntime, error) {
	var runtimeEarlier UpgradeProgramOrigins
	if rollback {
		runtimeEarlier = earlier
	}
	runtime, err := HoldInstalledUpgradeRuntime(folder, "user", programs, runtimeEarlier)
	if err != nil {
		return heldUserUpgradeRuntime{}, err
	}
	presenter, err := runtime.holdPresenter("user", programs, earlier)
	if err != nil {
		runtime.Close()
		return heldUserUpgradeRuntime{}, err
	}
	return heldUserUpgradeRuntime{runtime: runtime, presenter: presenter}, nil
}

func (u heldUserUpgradeRuntime) close() {
	if u.presenter.File != nil {
		_ = u.presenter.File.Close()
	}
	u.runtime.Close()
}

func (u heldUserUpgradeRuntime) start(ctx context.Context, output io.Writer) error {
	if err := StartGuard(); err != nil {
		return err
	}
	chosen, err := bootstrap.SelectInstalled(ctx)
	if err != nil || chosen.EndpointFromEnvironment || !SamePrograms(chosen.Server.Program, u.runtime.Console.File.Name()) {
		return errors.New("the installed core differs from the selected runtime")
	}
	client := resolution.NewVerifiedClient(chosen.Endpoint, 0, chosen.Server)
	hooks := StartHooks{
		Guard:    StartGuard,
		Activate: u.runtime.startUserSupervisor,
		Ready:    func(ctx context.Context) (bool, error) { return StartReadyWith(ctx, client) },
	}
	if err := StartInstalled(ctx, hooks); err != nil {
		return err
	}
	if u.presenter.File != nil {
		if err := launchHeldUpgradePresenter(ctx, u.presenter, output); err != nil {
			return err
		}
	}
	return printPresenterStatus(output, "runtime ready")
}

func (p *HeldUpgradeRuntime) startUserSupervisor(ctx context.Context) error {
	if err := SystemExclusionEnv().Refusal(p.Console.File.Name()); err != nil {
		return errors.New("an upgrade still holds the installed runtime")
	}
	instance, _, err := SupervisorForActivation(CurrentSupervisor)
	if (err != nil && !errors.Is(err, os.ErrNotExist)) || instance != "" {
		return errors.New("the per-user runtime does not have an unambiguous desktop supervisor route")
	}
	profile, err := bootstrap.CurrentProfileView()
	if err != nil {
		return errors.New("the per-user runtime profile could not be verified")
	}
	boundary := time.Now().UnixNano()
	supervisor, pid, err := p.Supervisor.launchUserSupervisor(ctx, profile.Virtualized, boundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(supervisor)
	main, _, err := p.Console.waitForNewChild(ctx, pid, boundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(main)
	if err := p.Supervisor.ProveNewProcess(ctx, supervisor, boundary); err != nil {
		return err
	}
	return proveUpgradeDesktopProcess(main)
}

func (p HeldUpgradeProgram) launchUserSupervisor(ctx context.Context, virtualProfile bool, boundary int64) (windows.Handle, uint32, error) {
	args := []string{"serve", "supervisor"}
	if virtualProfile {
		return launchThroughUpgradeShell(ctx, p, boundary, args...)
	}
	flags := uint32(DetachedProcess | CreateNewProcessGroup)
	process, pid, err := p.launchUserSupervisorDirect(ctx, args, flags|CreateBreakawayFromJob, boundary)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return process, pid, err
	}
	// Without a desktop shell the held start ends here and the account's
	// ordinary activation starts the restored runtime outside the
	// installer's job.
	return launchThroughUpgradeShell(ctx, p, boundary, args...)
}

func (p HeldUpgradeProgram) launchUserSupervisorDirect(ctx context.Context, args []string, flags uint32, boundary int64) (windows.Handle, uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	image := p.File.Name()
	cmd := childproc.Hidden(exec.Command(image, args...))
	cmd.Dir = filepath.Dir(image)
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= flags
	if err := cmd.Start(); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return 0, 0, windows.ERROR_ACCESS_DENIED
		}
		return 0, 0, errors.New("the verified supervisor could not be started")
	}
	pid := uint32(cmd.Process.Pid)
	process, err := p.pinNewProcess(ctx, pid, boundary)
	releaseErr := cmd.Process.Release()
	if err != nil {
		return 0, 0, errors.New("the launched supervisor could not be verified")
	}
	if releaseErr != nil {
		return 0, 0, errors.Join(errors.New("the verified supervisor handle could not be released"), windows.CloseHandle(process))
	}
	if err := proveUpgradeDesktopProcess(process); err != nil {
		return 0, 0, errors.Join(err, windows.CloseHandle(process))
	}
	return process, pid, nil
}
