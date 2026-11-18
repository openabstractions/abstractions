package oasetup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// SERVICE_USER_OWN_PROCESS. sc.exe offers it as `type= userown`; x/sys does not
// name it. VISION.md 2026-09-10 "Host S is unnecessary" measured the SCM
// accepting it for a third-party binary.
const serviceUserOwnProcess = 0x50

const hostUsage = `Usage: openabstractions host register|unregister|restore-previous
       openabstractions host sandbox-roots grant|revoke|show

  register    write the per-user service template OpenAbstractionsSupervisor:
              image openabstractions.exe beside this program, "serve supervisor
              --service", demand start, restart after 3s,
              10s, then every 30s. Rewrites an existing registration.
  register --folder F --programs P --keep-previous PRODUCT
              first keep the commands of the template and its instances for
              the installing product PRODUCT; restore-previous PRODUCT
              writes them back.
  unregister  stop and delete every per-session instance and the template,
              confirming each process exit within one 60-second budget.
  sandbox-roots
              the entries letting the box of each app whose declaration
              widens it read the attributes of the system drive's root and
              the profiles folder (see host sandbox-roots --help).

register, unregister and sandbox-roots grant|revoke need an administrator token. A failure is also appended to
%ProgramData%\abstraction\upgrade-v1\installer-actions.txt, because Windows
Installer discards the output of the custom actions that run them.
`

type HostRegistration interface {
	Register() error
	Unregister() error
}

var MachineHostRegistrar = func(output io.Writer) HostRegistration { return SystemHostRegistrar(output) }

var RecordHostRegistrationFailure = func(command string, err error) {
	RecordInstallerFailure(InstallerActionsPath, "machine", "host "+command, err, time.Now())
}

// Machine template registration uses the SCM's administrator checks. It has no
// account settings state to protect with the account lifecycle lock.
func HostCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && args[0] == "sandbox-roots" {
		return SandboxRootsCommand(args[1:], output, diagnostics, systemSandboxRootOps())
	}
	if ContainsHelp(args) {
		_, err := io.WriteString(output, hostUsage)
		return err
	}
	if len(args) == 2 && args[0] == "restore-previous" {
		r := SystemHostRegistrar(io.Discard)
		access, done, err := r.commandsAccess()
		if err == nil {
			defer done()
			var record *UpgradeExclusion
			if record, _, err = SystemExclusionEnv().Load("machine"); err == nil {
				var folders []string
				if record != nil {
					folders = record.Folders
				}
				err = RestorePreviousHostCommands(args[1], r.Name, folders, access, output)
			}
		}
		if err != nil {
			RecordHostRegistrationFailure("restore-previous", err)
		}
		return err
	}
	if len(args) == 7 && args[0] == "register" && args[1] == "--folder" && args[3] == "--programs" && args[5] == "--keep-previous" {
		r := SystemHostRegistrar(io.Discard)
		access, done, err := r.commandsAccess()
		if err == nil {
			err = KeepPreviousHostCommands(args[6], r.Name, access)
			done()
		}
		if err == nil {
			err = registerInstalledUpgradeHost(args[2], args[4], output)
		}
		if err != nil {
			RecordHostRegistrationFailure("register", err)
		}
		return err
	}
	if len(args) == 5 && args[0] == "register" && args[1] == "--folder" && args[3] == "--programs" {
		err := registerInstalledUpgradeHost(args[2], args[4], output)
		if err != nil {
			RecordHostRegistrationFailure("register", err)
		}
		return err
	}
	switch {
	case len(args) == 0:
		return CommandMistake(diagnostics, "host: a command is required", "openabstractions host --help")
	case len(args) > 1:
		return CommandMistake(diagnostics, "host: unexpected arguments", "openabstractions host --help")
	case args[0] != "register" && args[0] != "unregister":
		return CommandMistake(diagnostics, fmt.Sprintf("host: no command called %q", args[0]), "openabstractions host --help")
	}
	registrar := MachineHostRegistrar(output)
	var err error
	if args[0] == "register" {
		err = registrar.Register()
	} else {
		err = registrar.Unregister()
	}
	if err != nil {
		RecordHostRegistrationFailure(args[0], err)
	}
	return err
}

func registerInstalledUpgradeHost(folder, argument string, output io.Writer) error {
	programs, err := ParseUpgradePackagePrograms(argument)
	if err != nil {
		return fmt.Errorf("service registration was left alone: %w", err)
	}
	held, err := HoldInstalledUpgradeRuntime(folder, "machine", programs, nil)
	if err != nil {
		return fmt.Errorf("service registration was left alone: %w", err)
	}
	defer held.Close()
	registrar := SystemHostRegistrar(io.Discard)
	registrar.Image = func() (string, error) { return held.Console.File.Name(), nil }
	if err := registrar.Register(); err != nil {
		return err
	}
	// A session that has not signed out since a 0.9.0 install keeps an
	// instance naming the windowless stub, which cannot answer the service
	// manager. The rewrite fails open: an instance left alone is recreated
	// from the template at the next sign-in.
	if err := registrar.rewriteInstances(HostServiceCommand(held.Console.File.Name())); err != nil {
		RecordHostRegistrationFailure("register instances", err)
		if err := printLine(output, "a per-session service instance keeps its old image until sign-out: "+err.Error()); err != nil {
			return err
		}
	}
	return printLine(output, "registered the verified OpenAbstractions supervisor")
}

// rewriteInstances gives every existing per-session instance the template's
// command. Windows copies the template into an instance only when it creates
// the instance at sign-in.
func (r hostRegistrar) rewriteInstances(command string) error {
	m, err := r.Manager(windows.SC_MANAGER_CONNECT | windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(m)
	return RewriteServiceCommands(command, func() ([]string, error) { return instances(m, r.Name) },
		func(name string) (string, error) {
			s, err := openService(m, name, windows.SERVICE_QUERY_CONFIG)
			if err != nil {
				return "", err
			}
			defer s.Close()
			config, err := s.Config()
			return config.BinaryPathName, err
		},
		func(name, command string) error {
			s, err := openService(m, name, windows.SERVICE_CHANGE_CONFIG)
			if err != nil {
				return err
			}
			defer s.Close()
			binary, err := windows.UTF16PtrFromString(command)
			if err != nil {
				return err
			}
			return windows.ChangeServiceConfig(s.Handle, windows.SERVICE_NO_CHANGE, windows.SERVICE_NO_CHANGE,
				windows.SERVICE_NO_CHANGE, binary, nil, nil, nil, nil, nil, nil)
		})
}

func openService(m windows.Handle, name string, access uint32) (*mgr.Service, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenService(m, p, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: h}, nil
}

// RewriteServiceCommands sets command on each listed service whose command
// differs. It tries every service and reports each failure.
func RewriteServiceCommands(command string, list func() ([]string, error), current func(string) (string, error),
	change func(string, string) error) error {
	names, err := list()
	if err != nil {
		return fmt.Errorf("cannot enumerate host service instances: %w", err)
	}
	var failed []error
	for _, name := range names {
		existing, err := current(name)
		if err == nil && existing == command {
			continue
		}
		if err := change(name, command); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(failed...)
}

type hostRegistrar struct {
	Name, display string
	Image         func() (string, error)
	Manager       func(access uint32) (windows.Handle, error)
	output        io.Writer
	Budget        time.Duration
}

func SystemHostRegistrar(output io.Writer) hostRegistrar {
	return hostRegistrar{
		Name:    HostServiceName,
		display: hostServiceDisplay,
		Image:   func() (string, error) { return consoleImage(os.Executable, os.Stat) },
		Manager: func(access uint32) (windows.Handle, error) { return windows.OpenSCManager(nil, nil, access) },
		output:  output,
		Budget:  time.Minute,
	}
}

// HostServiceCommand is the registered image path and arguments.
func HostServiceCommand(image string) string {
	return windows.EscapeArg(image) + " serve supervisor --service"
}

// Register refuses a missing console image before it opens the SCM, so the
// refusal is what an unprivileged run reports. The service manager starts the
// console image without a console window, and a service process must answer
// the service manager itself, so the template never names the windowless
// stub. A 0.9.0 template named it; register rewrites it.
func (r hostRegistrar) Register() error {
	exe, err := r.Image()
	if err != nil {
		return err
	}
	m, err := r.Manager(windows.SC_MANAGER_CONNECT | windows.SC_MANAGER_CREATE_SERVICE)
	if err != nil {
		return fmt.Errorf("registering the per-user service template needs an administrator token: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	name, err := windows.UTF16PtrFromString(r.Name)
	if err != nil {
		return err
	}
	display, err := windows.UTF16PtrFromString(r.display)
	if err != nil {
		return err
	}
	binary, err := windows.UTF16PtrFromString(HostServiceCommand(exe))
	if err != nil {
		return err
	}
	// No account and no password: a per-user service runs as whoever signs in.
	h, existed, err := RegistrationHandle(
		func(access uint32) (windows.Handle, error) {
			return windows.CreateService(m, name, display, access,
				serviceUserOwnProcess, windows.SERVICE_DEMAND_START, windows.SERVICE_ERROR_NORMAL,
				binary, nil, nil, nil, nil, nil)
		},
		func(access uint32) (windows.Handle, error) { return windows.OpenService(m, name, access) },
	)
	if err != nil {
		return fmt.Errorf("registering %s: %w", r.Name, err)
	}
	defer windows.CloseServiceHandle(h)
	// A repair or upgrade rewrites a registration an older package made, which
	// named jobdw.exe.
	if existed {
		if err := windows.ChangeServiceConfig(h, serviceUserOwnProcess, windows.SERVICE_DEMAND_START,
			windows.SERVICE_ERROR_NORMAL, binary, nil, nil, nil, nil, nil, display); err != nil {
			return fmt.Errorf("rewriting %s, which was already registered: %w", r.Name, err)
		}
	}
	if err := setRecovery(h, r.Name); err != nil {
		return fmt.Errorf("recovery policy for %s: %w", r.Name, err)
	}
	_, err = fmt.Fprintf(r.output, "registered %s -> %s\n", r.Name, HostServiceCommand(exe))
	return err
}

// RegistrationHandle acquires the rights needed by both configuration and
// restart recovery, including on repair. ChangeServiceConfig2 requires
// SERVICE_START when the recovery actions contain SC_ACTION_RESTART:
// https://learn.microsoft.com/en-us/windows/win32/api/winsvc/nf-winsvc-changeserviceconfig2w
func RegistrationHandle(create, open func(uint32) (windows.Handle, error)) (windows.Handle, bool, error) {
	access := uint32(windows.SERVICE_CHANGE_CONFIG | windows.SERVICE_START)
	h, err := create(access)
	existed := errors.Is(err, windows.ERROR_SERVICE_EXISTS)
	if existed {
		h, err = open(access)
	}
	return h, existed, err
}

// setRecovery configures restart delays of 3s, 10s, then 30s. The SCM repeats
// the final action on later failures; the count resets after an hour without
// one. https://learn.microsoft.com/en-us/windows/win32/api/winsvc/ns-winsvc-service_failure_actionsw
func setRecovery(h windows.Handle, name string) error {
	s := &mgr.Service{Name: name, Handle: h}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 3 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}, uint32(time.Hour/time.Second)); err != nil {
		return err
	}
	// Without this the actions fire only when the process dies without
	// reporting SERVICE_STOPPED; a host that reports failure after Running is
	// the case recovery exists for.
	return s.SetRecoveryActionsOnNonCrashFailures(true)
}

// Unregister stops and deletes every instance, then the template. Nothing
// registered is not a failure.
func (r hostRegistrar) Unregister() error {
	ctx, cancel := context.WithTimeout(context.Background(), r.Budget)
	defer cancel()
	m, err := r.Manager(windows.SC_MANAGER_CONNECT | windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return fmt.Errorf("removing the per-user service template needs an administrator token: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	gone, err := RemoveServices(ctx, r.Name, func() ([]string, error) { return instances(m, r.Name) }, func(ctx context.Context, name string) (bool, error) {
		return deleteService(ctx, m, name)
	})
	if err != nil {
		return err
	}
	if gone == 0 {
		_, err = fmt.Fprintf(r.output, "no %s registration was present\n", r.Name)
		return err
	}
	_, err = fmt.Fprintf(r.output, "removed %d %s registration(s)\n", gone, r.Name)
	return err
}

// RemoveServices removes every listed instance and then the template within
// the shared budget, and refuses an instance that appeared meanwhile.
func RemoveServices(ctx context.Context, template string, list func() ([]string, error), remove func(context.Context, string) (bool, error)) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	names, err := list()
	if err != nil {
		return 0, fmt.Errorf("cannot enumerate host service instances: %w", err)
	}
	gone := 0
	for _, name := range append(names, template) {
		if err := ctx.Err(); err != nil {
			return gone, err
		}
		removed, err := remove(ctx, name)
		if err != nil {
			return gone, fmt.Errorf("host service %s removal failed: %w", name, err)
		}
		if removed {
			gone++
		}
	}
	if err := ctx.Err(); err != nil {
		return gone, err
	}
	after, err := list()
	if err != nil {
		return gone, fmt.Errorf("cannot verify the host service instance set after removal: %w", err)
	}
	known := map[string]bool{}
	for _, name := range names {
		known[name] = true
	}
	for _, name := range after {
		if !known[name] {
			return gone, fmt.Errorf("new host service instance appeared during removal: %s", name)
		}
	}
	return gone, nil
}

// instances names the per-session clones <template>_<luid>. Deleting the
// template leaves them, so each is removed by name.
func instances(m windows.Handle, template string) ([]string, error) {
	all, err := (&mgr.Mgr{Handle: m}).ListServices()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range all {
		if strings.HasPrefix(n, template+"_") {
			out = append(out, n)
		}
	}
	return out, nil
}

func deleteService(ctx context.Context, m windows.Handle, name string) (bool, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false, err
	}
	h, err := windows.OpenService(m, p, windows.SERVICE_STOP|windows.SERVICE_QUERY_STATUS|windows.DELETE)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return false, nil
		}
		return false, err
	}
	defer windows.CloseServiceHandle(h)
	return StopAndDeleteService(ctx, RemovalOps{
		Query: func() (windows.SERVICE_STATUS_PROCESS, error) {
			var status windows.SERVICE_STATUS_PROCESS
			var needed uint32
			err := windows.QueryServiceStatusEx(h, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&status)), uint32(unsafe.Sizeof(status)), &needed)
			return status, err
		},
		Stop: func() error {
			var status windows.SERVICE_STATUS
			return windows.ControlService(h, windows.SERVICE_CONTROL_STOP, &status)
		},
		Pin: func(pid uint32) (RemovalProcess, error) {
			h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
			if err != nil {
				return nil, err
			}
			return retainedServiceProcess{h}, nil
		},
		Remove: func() error { return windows.DeleteService(h) },
	})
}

type RemovalProcess interface {
	Exited() (bool, error)
	Close() error
}

type retainedServiceProcess struct{ handle windows.Handle }

func (p retainedServiceProcess) Close() error { return windows.CloseHandle(p.handle) }

func (p retainedServiceProcess) Exited() (bool, error) {
	state, err := windows.WaitForSingleObject(p.handle, 0)
	if err != nil {
		return false, err
	}
	switch state {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, fmt.Errorf("unexpected process wait state %d", state)
	}
}

type RemovalOps struct {
	Query func() (windows.SERVICE_STATUS_PROCESS, error)
	Stop  func() error
	Pin   func(uint32) (RemovalProcess, error)
	// remove, when set, deletes the service after its process exit is confirmed.
	Remove func() error
}

// StopAndDeleteService pins the process the SCM names and requeries before
// requesting a stop, keeps that handle until both STOPPED and process exit are
// observed, and deletes nothing after the shared deadline.
func StopAndDeleteService(ctx context.Context, ops RemovalOps) (bool, error) {
	var process RemovalProcess
	var pid uint32
	defer func() {
		if process != nil {
			process.Close()
		}
	}()
	stopSent := false
	observedActive := false
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		status, err := ops.Query()
		if err != nil {
			return false, err
		}
		if err = ctx.Err(); err != nil {
			return false, err
		}
		if status.CurrentState == windows.SERVICE_STOPPED {
			if process == nil && observedActive {
				return false, errors.New("stopped host service has no retained process identity to confirm exit")
			}
			if process != nil {
				exited, err := process.Exited()
				if err != nil {
					return false, err
				}
				if !exited {
					if err = waitRemoval(ctx); err != nil {
						return false, err
					}
					continue
				}
			}
			if err = ctx.Err(); err != nil {
				return false, err
			}
			if ops.Remove != nil {
				if err = ops.Remove(); err != nil {
					return false, err
				}
			}
			return true, nil
		}
		observedActive = true
		if status.ServiceType&windows.SERVICE_WIN32_OWN_PROCESS == 0 || status.ServiceType&windows.SERVICE_WIN32_SHARE_PROCESS != 0 {
			return false, errors.New("refusing process-exit assumptions for a shared or unsupported service type")
		}
		if process == nil {
			// The SCM does not guarantee a valid PID while start or stop is pending.
			if status.CurrentState == windows.SERVICE_START_PENDING || status.CurrentState == windows.SERVICE_STOP_PENDING {
				if err = waitRemoval(ctx); err != nil {
					return false, err
				}
				continue
			}
			if status.ProcessId == 0 {
				return false, errors.New("active host service has no process identity")
			}
			pid = status.ProcessId
			process, err = ops.Pin(pid)
			if err != nil {
				return false, fmt.Errorf("retain host service process: %w", err)
			}
			confirmed, err := ops.Query()
			if err != nil {
				return false, err
			}
			if confirmed.ProcessId != pid || confirmed.CurrentState == windows.SERVICE_STOPPED {
				return false, errors.New("host service process changed while retaining identity")
			}
			continue
		}
		if status.ProcessId != 0 && status.ProcessId != pid {
			return false, errors.New("host service process changed during removal")
		}
		if !stopSent && status.CurrentState != windows.SERVICE_STOP_PENDING {
			if err = ctx.Err(); err != nil {
				return false, err
			}
			err = ops.Stop()
			if err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
				return false, fmt.Errorf("stop host service: %w", err)
			}
			stopSent = true
		}
		if err = waitRemoval(ctx); err != nil {
			return false, err
		}
	}
}

func waitRemoval(ctx context.Context) error {
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
