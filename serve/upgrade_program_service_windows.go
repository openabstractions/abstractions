package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

func serviceStartMachine(ctx context.Context, request serviceRequest, output io.Writer) error {
	return startAfterUpgradeRollback(ctx, request, output, func(record *upgradeExclusion, programs map[string]string,
		earlier upgradeProgramOrigins) (preparedUpgradeStart, error) {
		folders, err := upgradeRollbackFolders(request, record)
		if err != nil {
			return preparedUpgradeStart{}, err
		}
		services, err := prepareMachineUpgradeServices(folders, programs, earlier)
		if err != nil {
			return preparedUpgradeStart{}, err
		}
		if len(services) == 0 {
			return preparedUpgradeStart{}, nil
		}
		return preparedUpgradeStart{release: func() { closeUpgradeServices(services) }, run: func(ctx context.Context) error {
			for _, row := range services {
				if err := row.start(ctx); err != nil {
					return err
				}
			}
			return printPresenterStatus(output, fmt.Sprintf("proved %d stopped supervisor service start(s)", len(services)))
		}}, nil
	})
}

type heldUpgradeService struct {
	service  *mgr.Service
	programs *heldUpgradeRuntime
	command  string
	// image is the program file the registration names: the console image
	// from 0.9.1, the windowless image a 0.9.0 template named.
	image         string
	startBoundary int64
}

// registeredSupervisorImage is the program in tools that the service command
// names, or "" when it names neither supervisor image there.
func registeredSupervisorImage(tools, command string) string {
	for _, name := range []string{upgradeConsoleProgram, windowlessName} {
		if hostServiceCommand(filepath.Join(tools, name)) == command {
			return name
		}
	}
	return ""
}

// serviceProgram is the held program the service manager starts.
func (s heldUpgradeService) serviceProgram() heldUpgradeProgram {
	if s.image == upgradeConsoleProgram {
		return s.programs.console
	}
	return s.programs.supervisor
}

func prepareMachineUpgradeServices(folders []string, programs map[string]string, earlier upgradeProgramOrigins) ([]heldUpgradeService, error) {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, errors.New("the installed supervisor services could not be read")
	}
	defer windows.CloseServiceHandle(manager)
	names, err := instances(manager, hostServiceName)
	if err != nil {
		return nil, errors.New("the installed supervisor services could not be listed")
	}
	var prepared []heldUpgradeService
	for _, name := range names {
		wide, err := windows.UTF16PtrFromString(name)
		if err != nil {
			closeUpgradeServices(prepared)
			return nil, errors.New("an installed supervisor service name could not be verified")
		}
		access := uint32(windows.SERVICE_QUERY_CONFIG | windows.SERVICE_QUERY_STATUS | windows.SERVICE_START)
		handle, err := windows.OpenService(manager, wide, access)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			continue
		}
		if err != nil {
			closeUpgradeServices(prepared)
			return nil, errors.New("an installed supervisor service could not be opened")
		}
		service := &mgr.Service{Name: name, Handle: handle}
		row, err := prepareUpgradeService(service, folders, programs, earlier)
		if row.programs == nil {
			_ = service.Close()
		}
		if err != nil {
			closeUpgradeServices(prepared)
			return nil, err
		}
		if row.programs != nil {
			prepared = append(prepared, row)
		}
	}
	return prepared, nil
}

func upgradeSupervisorServiceType(kind uint32) bool {
	const serviceUserInstance = 0x80
	return kind == serviceUserOwnProcess || kind == serviceUserOwnProcess|serviceUserInstance
}

func prepareUpgradeService(service *mgr.Service, folders []string, programs map[string]string, earlier upgradeProgramOrigins) (heldUpgradeService, error) {
	status, err := upgradeServiceProcess(service.Handle)
	if err != nil {
		return heldUpgradeService{}, errors.New("an installed supervisor service could not be queried")
	}
	if status.CurrentState != windows.SERVICE_STOPPED {
		return heldUpgradeService{}, nil
	}
	config, err := service.Config()
	if err != nil || !upgradeSupervisorServiceType(config.ServiceType) {
		return heldUpgradeService{}, errors.New("the installed supervisor service registration could not be verified")
	}
	for _, folder := range folders {
		// 0.9.0 registered the windowless image; 0.9.1 registers the console one.
		image := registeredSupervisorImage(filepath.Join(folder, "tools"), config.BinaryPathName)
		if image == "" {
			continue
		}
		held, err := holdInstalledUpgradeRuntime(folder, "machine", programs, earlier)
		if err != nil {
			return heldUpgradeService{}, err
		}
		return heldUpgradeService{service: service, programs: held, command: config.BinaryPathName, image: image, startBoundary: time.Now().UnixNano()}, nil
	}
	return heldUpgradeService{}, errors.New("the registered supervisor is outside the verified upgrade folders")
}

func closeUpgradeServices(rows []heldUpgradeService) {
	for _, row := range rows {
		_ = row.service.Close()
		row.programs.close()
	}
}

func (s heldUpgradeService) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	config, err := s.service.Config()
	if err != nil || config.BinaryPathName != s.command || !upgradeSupervisorServiceType(config.ServiceType) {
		return errors.New("the verified supervisor service registration changed")
	}
	if err := windows.StartService(s.service.Handle, 0, nil); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return errors.New("the verified supervisor service could not be started")
	}
	const censusInterval = 50 * time.Millisecond
	for ctx.Err() == nil {
		status, err := upgradeServiceProcess(s.service.Handle)
		if err != nil || status.CurrentState == windows.SERVICE_STOPPED {
			return errors.New("the verified supervisor service did not remain active")
		}
		if status.CurrentState == windows.SERVICE_RUNNING && status.ProcessId != 0 {
			return s.proveProcesses(ctx, status.ProcessId)
		}
		sleepContext(ctx, censusInterval)
	}
	return errors.New("the verified supervisor service did not start in time")
}

func (s heldUpgradeService) proveProcesses(ctx context.Context, pid uint32) error {
	supervisor, err := s.serviceProgram().pinNewProcess(ctx, pid, s.startBoundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(supervisor)
	main, _, err := s.programs.console.waitForNewChild(ctx, pid, s.startBoundary)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(main)
	status, err := upgradeServiceProcess(s.service.Handle)
	if err != nil || status.ProcessId != pid || status.CurrentState != windows.SERVICE_RUNNING {
		return errors.New("the service no longer owns the proved supervisor process")
	}
	config, err := s.service.Config()
	if err != nil || config.BinaryPathName != s.command || !upgradeSupervisorServiceType(config.ServiceType) {
		return errors.New("the verified supervisor service registration changed")
	}
	if err := s.serviceProgram().proveNewProcess(ctx, supervisor, s.startBoundary); err != nil {
		return err
	}
	return s.programs.console.proveNewProcess(ctx, main, s.startBoundary)
}

func upgradeServiceProcess(handle windows.Handle) (windows.SERVICE_STATUS_PROCESS, error) {
	var status windows.SERVICE_STATUS_PROCESS
	var needed uint32
	err := windows.QueryServiceStatusEx(handle, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&status)), uint32(unsafe.Sizeof(status)), &needed)
	return status, err
}
