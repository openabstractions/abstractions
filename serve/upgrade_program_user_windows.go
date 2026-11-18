package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	"golang.org/x/sys/windows"
)

type heldUserUpgradeRuntime struct {
	runtime   *heldUpgradeRuntime
	presenter heldUpgradeProgram
}

func serviceStartUser(ctx context.Context, request serviceRequest, output io.Writer) error {
	return startAfterUpgradeRollback(ctx, request, output, func(record *upgradeExclusion, programs map[string]string,
		earlier upgradeProgramOrigins) (preparedUpgradeStart, error) {
		folders, err := userUpgradeRollbackFolders(request, record, msiProductInfo)
		if err != nil {
			return preparedUpgradeStart{}, err
		}
		if err := startGuard(); err != nil {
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
			for _, runtime := range held {
				if err := runtime.start(ctx, output); err != nil {
					return err
				}
			}
			return nil
		}}, nil
	})
}

func userUpgradeRollbackFolders(request serviceRequest, record *upgradeExclusion, info productInfoFunc) ([]string, error) {
	if request.folder != "" {
		if !productVersionPattern.MatchString(request.version) {
			return nil, errors.New("the removing per-user core version could not be verified")
		}
		return upgradeRollbackFolders(request, record)
	}
	products, err := relatedProducts(request.related, info)
	if err != nil {
		return nil, errors.New("the related per-user cores could not be verified")
	}
	var folders []string
	for _, product := range products {
		folder, err := userInstallFolder(product.location)
		if err != nil || !containsFolder(record.Folders, folder) {
			return nil, errors.New("a related per-user core is outside the verified upgrade folders")
		}
		if !containsFolder(folders, folder) {
			folders = append(folders, folder)
		}
	}
	return folders, nil
}

func prepareUserUpgradeRuntime(folder string, programs map[string]string, earlier upgradeProgramOrigins, rollback bool) (heldUserUpgradeRuntime, error) {
	var runtimeEarlier upgradeProgramOrigins
	if rollback {
		runtimeEarlier = earlier
	}
	runtime, err := holdInstalledUpgradeRuntime(folder, "user", programs, runtimeEarlier)
	if err != nil {
		return heldUserUpgradeRuntime{}, err
	}
	presenter, err := runtime.holdPresenter("user", programs, earlier)
	if err != nil {
		runtime.close()
		return heldUserUpgradeRuntime{}, err
	}
	return heldUserUpgradeRuntime{runtime: runtime, presenter: presenter}, nil
}

func (u heldUserUpgradeRuntime) close() {
	if u.presenter.file != nil {
		_ = u.presenter.file.Close()
	}
	u.runtime.close()
}

func (u heldUserUpgradeRuntime) start(ctx context.Context, output io.Writer) error {
	if err := startGuard(); err != nil {
		return err
	}
	chosen, err := bootstrap.SelectInstalled(ctx)
	if err != nil || chosen.EndpointFromEnvironment || !samePrograms(chosen.Server.Program, u.runtime.console.file.Name()) {
		return errors.New("the installed core differs from the selected runtime")
	}
	client := resolution.NewVerifiedClient(chosen.Endpoint, 0, chosen.Server)
	hooks := startHooks{
		guard:    startGuard,
		activate: u.runtime.startUserSupervisor,
		ready:    func(ctx context.Context) (bool, error) { return startReadyWith(ctx, client) },
	}
	if err := startInstalled(ctx, hooks); err != nil {
		return err
	}
	if u.presenter.file != nil {
		if err := launchHeldUpgradePresenter(ctx, u.presenter, output); err != nil {
			return err
		}
	}
	return printPresenterStatus(output, "runtime ready")
}

func (p *heldUpgradeRuntime) startUserSupervisor(ctx context.Context) error {
	if err := systemExclusionEnv().refusal(p.console.file.Name()); err != nil {
		return errors.New("an upgrade still holds the installed runtime")
	}
	instance, _, err := supervisorForActivation(currentSupervisor)
	if (err != nil && !errors.Is(err, os.ErrNotExist)) || instance != "" {
		return errors.New("the per-user runtime does not have an unambiguous desktop supervisor route")
	}
	profile, err := bootstrap.CurrentProfileView()
	if err != nil {
		return errors.New("the per-user runtime profile could not be verified")
	}
	boundary := time.Now().UnixNano()
	supervisor, pid, err := p.supervisor.launchUserSupervisor(ctx, profile.Virtualized, boundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(supervisor)
	main, _, err := p.console.waitForNewChild(ctx, pid, boundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(main)
	if err := p.supervisor.proveNewProcess(ctx, supervisor, boundary); err != nil {
		return err
	}
	return proveUpgradeDesktopProcess(main)
}

func (p heldUpgradeProgram) launchUserSupervisor(ctx context.Context, virtualProfile bool, boundary int64) (windows.Handle, uint32, error) {
	args := []string{"serve", "supervisor"}
	if virtualProfile {
		return launchThroughUpgradeShell(ctx, p, boundary, args...)
	}
	flags := uint32(detachedProcess | createNewProcessGroup)
	process, pid, err := p.launchUserSupervisorDirect(ctx, args, flags|createBreakawayFromJob, boundary)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return process, pid, err
	}
	process, pid, err = launchThroughUpgradeShell(ctx, p, boundary, args...)
	if !errors.Is(err, errNoShell) {
		return process, pid, err
	}
	// This refusal occurs before a shell dispatch was attempted.
	return p.launchUserSupervisorDirect(ctx, args, flags, boundary)
}

func (p heldUpgradeProgram) launchUserSupervisorDirect(ctx context.Context, args []string, flags uint32, boundary int64) (windows.Handle, uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	image := p.file.Name()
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
