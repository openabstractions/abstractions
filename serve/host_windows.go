package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/serve/internal/runtimehost"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// `openabstractions serve supervisor` owns the Windows runtime
// lifetime in both
// install scopes. Per-user, a Startup shortcut and `openabstractions start` run
// it; it holds a hidden session window for Restart Manager shutdown and
// registers for restart, so an upgrade that ends it gets it back. Machine
// scope registers `openabstractions.exe serve supervisor --service` as the
// per-user service template; the SCM restarts the host and the host restarts
// its runtime child. The child is `openabstractions.exe serve runtime
// --supervised` in a kill-on-close job object.

const (
	hostServiceName    = "OpenAbstractionsSupervisor"
	hostServiceDisplay = "OpenAbstractions supervisor"
	windowlessName     = "openabstractionsw.exe"

	// The SCM kills a service that has not answered a stop within its wait
	// hint. The child's graceful and forced budgets fit inside it.
	hostStopWait = 10 * time.Second
	// runtimeShutdownWait is how long the supervisor waits for its child to
	// stop on its own before forcing it. The child's job drain fits inside
	// it (RUN-U3).
	runtimeShutdownWait = 5 * time.Second
	runtimeForceWait    = 2 * time.Second

	restartNoCrash  = 0x1
	restartNoHang   = 0x2
	restartNoReboot = 0x8
	// hostRestartFlags restarts the host only after an update ended it.
	hostRestartFlags = restartNoCrash | restartNoHang | restartNoReboot
	// hostRestartCommand is what Windows appends to the image path.
	hostRestartCommand = "serve supervisor"
)

var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	registerApplicationRestart    = kernel32.NewProc("RegisterApplicationRestart")
	getApplicationRestartSettings = kernel32.NewProc("GetApplicationRestartSettings")
	getConsoleWindow              = kernel32.NewProc("GetConsoleWindow")
)

const serveHostUsage = `Usage: openabstractions serve supervisor [--service]

The per-user service that keeps the runtime running: starts
"openabstractions.exe serve runtime --supervised" beside this program, restarts it after failure (2s, 10s,
30s, then exits with failure) and ends it at sign-out or when Windows Installer
replaces the installation. Diagnostics go to
%LOCALAPPDATA%\openabstractions\host\host.log.

  --service   run under the service control manager; the registered per-user
              service template passes this

Exit codes: 0 done (a clean stop), 1 not now (the restart budget was used
up, or an upgrade of this installation is in progress), 3 refused (this
process sees a packaged app's private copy of AppData).
`

func serveHost(args []string) error {
	if containsHelp(args) {
		_, err := io.WriteString(os.Stdout, serveHostUsage)
		return err
	}
	flags := flag.NewFlagSet("host", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	service := flags.Bool("service", false, "run under the service control manager; the registered per-user service template passes this")
	// serveHostUsage already documents --service; the fallback on a genuine
	// parse error prints it once, not a second time as flag.PrintDefaults'
	// own single-dash listing, and flags.SetOutput(io.Discard) keeps the flag
	// package from also printing its own raw, unprefixed copy of the error.
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	if err := flags.Parse(args); err != nil {
		return badFlag(flags, os.Stderr, "serve supervisor", serveHostUsage, args, err)
	}
	if flags.NArg() != 0 {
		return flagMistake(os.Stderr, "serve supervisor", serveHostUsage, "takes no arguments")
	}
	releaseSettings, err := runtimeSettingsGuard(context.Background(), runtimeFlags{})
	if err != nil {
		return err
	}
	defer releaseSettings()
	if !*service {
		// Refused before the host log is opened, so a contained host writes nothing.
		if err := refuseVirtualizedProfile("serve supervisor", bootstrap.CurrentProfileView); err != nil {
			return err
		}
	}
	diagnostics := openHostLog()
	defer diagnostics.Close()
	mode := "user"
	if *service {
		mode = "service"
	}
	diagnostics.logf("%s", hostStartupDiagnostics(mode))
	if *service {
		return runHostService(diagnostics)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	plan := installedHostPlan(diagnostics)
	plan.presenter = installedPresenterSupervision(diagnostics.logf).run
	return runUserHost(ctx, plan, restartRegistration(diagnostics), diagnostics)
}

// restartRegistration is registerForRestart for a supervisor with a console
// window. Restart Manager restarts the registering image, and this image is
// the console one: a supervisor started without a console window, by the
// windowless stub, leaves the registration to the stub, which registers the
// same command for itself.
func restartRegistration(diagnostics *hostLog) func(string, uint32) error {
	if window, _, _ := getConsoleWindow.Call(); window != 0 {
		return registerForRestart
	}
	return func(command string, _ uint32) error {
		diagnostics.logf("restart registration of %q is left to %s", command, windowlessName)
		return nil
	}
}

// runUserHost refuses during an upgrade, registers for restart before the
// runtime is ready, and supervises until the session or a Restart Manager
// shutdown ends it.
func runUserHost(ctx context.Context, plan hostPlan, register func(string, uint32) error, diagnostics *hostLog) error {
	if plan.guard != nil {
		if err := plan.guard(); err != nil {
			diagnostics.logf("refused: %v", err)
			return err
		}
	}
	return withSessionShutdown(ctx, func(ctx context.Context) error {
		if err := register(hostRestartCommand, hostRestartFlags); err != nil {
			diagnostics.logf("restart registration failed: %v", err)
			return fmt.Errorf("serve supervisor: register for restart: %w", err)
		}
		err := plan.run(ctx)
		if err != nil {
			diagnostics.logf("host ends with failure: %v", err)
		} else {
			diagnostics.logf("host stopped")
		}
		return err
	})
}

func installedHostPlan(diagnostics *hostLog) hostPlan {
	crash := newRuntimeCrashFiles(installedCrashDir(), diagnostics.logf)
	return hostPlan{
		start: func(ctx context.Context) (runtimeChild, error) {
			args, handles := crash.launch()
			defer handles.close()
			return startInstalledRuntime(ctx, diagnostics, args, handles.inherit())
		},
		crash:  crash,
		served: runtimeServed,
		guard:  hostUpgradeGuard,
		claim:  claimInstalledSupervisor,
		logf:   diagnostics.logf,
	}
}

// claimInstalledSupervisor takes the account's one supervisor claim, beside
// the host log. Every launcher (start, the service instance, Restart Manager,
// a Run value) starts `serve supervisor`; the claim makes those starts one.
func claimInstalledSupervisor(ctx context.Context) (func(), error) {
	path, err := hostLogPath()
	if err != nil {
		return nil, err
	}
	return claimExclusive(ctx, filepath.Join(filepath.Dir(path), "supervisor"), hostClaimWait)
}

func startInstalledRuntime(ctx context.Context, diagnostics *hostLog, args []string, inherit []uintptr) (runtimeChild, error) {
	o := installedRuntimeOptions(diagnostics)
	o.Args = append(o.Args, args...)
	o.Inherit = inherit
	return runtimehost.Start(ctx, o)
}

// installedCrashDir holds the runtime's private crash files beside the host
// log; empty when the host log has no place.
func installedCrashDir() string {
	path, err := hostLogPath()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(path), "crash")
}

// installedRuntimeOptions leaves readiness to the start context: the starting
// caller's deadline bounds the wait for READY.
func installedRuntimeOptions(diagnostics *hostLog) runtimehost.Options {
	o := runtimehost.Options{ShutdownTimeout: runtimeShutdownWait, ForceTimeout: runtimeForceWait}
	if diagnostics != nil {
		// serveHost retains this sink until its user/service plan has joined
		// the runtime. Stdout remains the dedicated readiness pipe.
		o.Stderr, _ = diagnostics.file.(*os.File)
	}
	return o
}

// runtimeServed reports whether a listener already holds the default resolver
// endpoint: its pipe opens, or every instance of it is busy. It sends no
// request and waits for no answer, so a busy runtime counts as present
// however late it would answer. The client side asks for identification
// only, so whatever holds the pipe cannot act as this host.
func runtimeServed(ctx context.Context) bool {
	endpoint, err := resolution.CheckedDefaultEndpoint()
	if err != nil || ctx.Err() != nil {
		return false
	}
	name, err := windows.UTF16PtrFromString(listen.Endpoint(endpoint))
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err == nil {
		//unchecked: the probe handle carried nothing; a failed close leaves only this host's own handle
		windows.CloseHandle(h)
		return true
	}
	return errors.Is(err, windows.ERROR_PIPE_BUSY)
}

func registerForRestart(command string, flags uint32) error {
	line, err := windows.UTF16PtrFromString(command)
	if err != nil {
		return err
	}
	if err := registerApplicationRestart.Find(); err != nil {
		return err
	}
	//unchecked: the HRESULT primary return is checked below; Call's raw GetLastError third field carries no separate information for a COM-style HRESULT call
	hr, _, _ := registerApplicationRestart.Call(uintptr(unsafe.Pointer(line)), uintptr(flags))
	if hr != 0 {
		return fmt.Errorf("RegisterApplicationRestart: HRESULT %#x", uint32(hr))
	}
	return nil
}

// restartSettings is GetApplicationRestartSettings for process: the registered
// command line and flags.
func restartSettings(process windows.Handle) (string, uint32, error) {
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	var flags uint32
	//unchecked: the HRESULT primary return is checked below; Call's raw GetLastError third field carries no separate information for a COM-style HRESULT call
	hr, _, _ := getApplicationRestartSettings.Call(uintptr(process), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&flags)))
	if hr != 0 {
		return "", 0, fmt.Errorf("GetApplicationRestartSettings: HRESULT %#x", uint32(hr))
	}
	return windows.UTF16ToString(buf[:size]), flags, nil
}

// hostStartupDiagnostics names the process and its token. Whether an
// administrator's per-user service instance runs with a full or a filtered
// token is unmeasured; the machine qualification reads this line to answer it.
func hostStartupDiagnostics(mode string) string {
	image, err := os.Executable()
	if err != nil {
		image = "unknown (" + err.Error() + ")"
	}
	elevated, elevationType := tokenElevation(windows.GetCurrentProcessToken())
	return fmt.Sprintf("serve supervisor start: mode=%s pid=%d image=%s TokenElevation=%s TokenElevationType=%s", mode, os.Getpid(), image, elevated, elevationType)
}

func tokenElevation(token windows.Token) (string, string) {
	var elevation, kind uint32
	var size uint32
	elevated := "unknown"
	if err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevation)), 4, &size); err == nil {
		elevated = fmt.Sprint(elevation != 0)
	} else {
		elevated += " (" + err.Error() + ")"
	}
	kindName := "unknown"
	if err := windows.GetTokenInformation(token, windows.TokenElevationType, (*byte)(unsafe.Pointer(&kind)), 4, &size); err == nil {
		switch kind {
		case 1:
			kindName = "default"
		case 2:
			kindName = "full"
		case 3:
			kindName = "limited"
		default:
			kindName = fmt.Sprint(kind)
		}
	} else {
		kindName += " (" + err.Error() + ")"
	}
	return elevated, kindName
}

// runHostService is what the SCM starts. A per-user service instance has
// ServicesPipeTimeout to reach the dispatcher; the dispatcher is never skipped.
func runHostService(diagnostics *hostLog) error {
	plan := installedHostPlan(diagnostics)
	err := svc.Run(hostServiceName, hostService{run: plan.run, guard: plan.guard, logf: diagnostics.logf})
	if errors.Is(err, windows.ERROR_FAILED_SERVICE_CONTROLLER_CONNECT) {
		return errors.New("serve supervisor --service is how the service manager starts the supervisor; run serve supervisor without --service here")
	}
	return err
}

type hostService struct {
	run   func(context.Context) error
	guard func() error
	logf  func(string, ...any)
}

func (h hostService) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	logf := h.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s <- svc.Status{State: svc.StartPending}
	// A refusal after Running is a service failure, which SCM recovery retries
	// after the installer releases the exclusion. A start failure is not.
	if h.guard != nil {
		if err := h.guard(); err != nil {
			s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
			logf("refused: %v", err)
			return true, 1
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()
	s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			return hostServiceResult(err, logf)
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				s <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending, WaitHint: uint32(hostStopWait / time.Millisecond)}
				stop()
				select {
				case err := <-done:
					return hostServiceResult(err, logf)
				case <-time.After(hostStopWait):
					return false, 0
				}
			}
		}
	}
}

// hostServiceResult reports a host that ended while the service was meant to
// run as a service-specific error, so recovery restarts it.
func hostServiceResult(err error, logf func(string, ...any)) (bool, uint32) {
	if err != nil {
		logf("service ends with failure: %v", err)
		return true, 1
	}
	return false, 0
}

// windowlessImage is the windowless stub launched detached: it starts the
// console image beside it with no console window. A Startup shortcut or a
// detached launch given the console image directly opens a console window at
// every sign-in.
func windowlessImage(executable func() (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	w := filepath.Join(filepath.Dir(exe), windowlessName)
	info, err := stat(w)
	if err != nil {
		return "", fmt.Errorf("%s is not beside %s: a console image registered or launched as the host opens a window at every sign-in, so it is refused: %w", windowlessName, filepath.Base(exe), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s beside %s is not a regular file", windowlessName, filepath.Base(exe))
	}
	return w, nil
}

// consoleImage is openabstractions.exe beside this program: the image the
// per-user service template runs.
func consoleImage(executable func() (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	c := filepath.Join(filepath.Dir(exe), upgradeConsoleProgram)
	info, err := stat(c)
	if err != nil {
		return "", fmt.Errorf("%s is not beside %s: %w", upgradeConsoleProgram, filepath.Base(exe), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s beside %s is not a regular file", upgradeConsoleProgram, filepath.Base(exe))
	}
	return c, nil
}

// hostLog appends diagnostics for a host that may have no console.
type hostLog struct {
	file io.WriteCloser
}

const hostLogLimit = 1 << 20

func hostLogPath() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "openabstractions", "host", "host.log"), nil
}

// openHostLog opens the diagnostics file, keeping one previous generation past
// hostLogLimit. A log that cannot be opened writes nowhere; diagnostics never
// decide whether the host runs.
func openHostLog() *hostLog {
	path, err := hostLogPath()
	if err != nil {
		return &hostLog{}
	}
	return openHostLogAt(path)
}

func openHostLogAt(path string) *hostLog {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return &hostLog{}
	}
	if info, err := os.Stat(path); err == nil && info.Size() > hostLogLimit {
		//unchecked: best-effort log rotation; a failed rename just leaves the next OpenFile appending to the existing file
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return &hostLog{}
	}
	return &hostLog{file: f}
}

func (l *hostLog) logf(format string, args ...any) {
	if l == nil || l.file == nil {
		return
	}
	writeHostLogLine(l.file, fmt.Sprintf(format, args...))
}

func (l *hostLog) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	return l.file.Close()
}
