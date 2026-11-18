package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstractions/serve/internal/knownfolders"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
	"github.com/openabstractions/abstractions/serve/internal/runtimehost"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

const (
	hostTestStartupTimeout   = 10 * time.Second
	hostTestShutdownTimeout  = 3 * time.Second
	hostTestForceTimeout     = 2 * time.Second
	hostTestFilePollInterval = 20 * time.Millisecond
)

// TestMain doubles as the supervised runtime child the host tests launch.
func TestMain(m *testing.M) {
	if endpoint := os.Getenv(selfAllowClientEnv); endpoint != "" {
		// runtime_gateway_scripthost_windows_test.go: a script host allowing itself.
		os.Exit(selfAllowClientMain(endpoint))
	}
	if spec := os.Getenv(jobSubmitterEnv); spec != "" {
		os.Exit(jobSubmitterMain(spec))
	}
	if endpoint := os.Getenv(awakeClientEnv); endpoint != "" {
		// download_wake_lease_windows_test.go: a second runtime-image process.
		os.Exit(awakeClientMain(endpoint))
	}
	if endpoint := os.Getenv(nativeChatClientEnv); endpoint != "" {
		// runtime_gateway_scripthost_windows_test.go: a native chat@1 client.
		os.Exit(nativeChatClientMain(endpoint))
	}
	if address := os.Getenv(gatewayClientEnv); address != "" {
		// runtime_gateway_lowintegrity_windows_test.go: an Ollama client.
		os.Exit(gatewayClientMain(address))
	}
	if spec := os.Getenv(damageReporterEnv); spec != "" {
		// report_damage_own_recipe_windows_test.go: a provider reporting damage.
		os.Exit(damageReporterMain(spec))
	}
	if argv := os.Getenv(agentLauncherEnv); argv != "" {
		// messages_asks_native_windows_test.go: an agent app starting its helper.
		os.Exit(agentLauncherMain(argv))
	}
	if name := os.Getenv(publisherAppEnv); name != "" {
		// publisher_grants_windows_test.go: a connecting app.
		os.Exit(publisherAppMain(name))
	}
	if mode := os.Getenv(crashChildVariable); mode != "" {
		// runtime_crash_test.go: crash with this process's output captured.
		crashChild(mode)
	}
	if len(os.Args) >= 2 && os.Args[1] == "declare" {
		// models_host_package_windows_test.go: an engine package's declare.
		os.Exit(packageDeclareStandIn(os.Args[2:]))
	}
	if len(os.Args) == 2 && os.Args[1] == integrationConnectionRemoveArgument {
		// application_turn_off_remove_windows_test.go: an installed
		// integration image taking its entry out.
		connectionRemoveStandIn()
	}
	if len(os.Args) >= 3 && os.Args[1] == engineCheckStandInArg {
		// engine_check_killed_windows_test.go: a package root's provider.
		engineCheckStandIn(os.Args[2])
	}
	if len(os.Args) == 3 && os.Args[1] == runtimeStandInArg {
		runtimeStandIn(os.Args[2])
	}
	if len(os.Args) >= 6 && os.Args[1] == "serve" && os.Args[2] == "runtime" && os.Args[3] == "--supervised" && os.Args[4] == "crash-supervised" {
		crashSupervisedChild(os.Args[5], os.Args[6:])
	}
	if len(os.Args) == 6 && os.Args[1] == "serve" && os.Args[2] == "runtime" && os.Args[3] == "--supervised" {
		switch os.Args[4] {
		case "diagnostic-child", "diagnostic-failure":
			fmt.Fprintln(os.Stderr, "owned runtime startup diagnostic")
			if os.Args[4] == "diagnostic-failure" {
				os.Exit(17)
			}
			fmt.Print("READY 1\n")
			io.Copy(io.Discard, os.Stdin)
			fmt.Fprintln(os.Stderr, "owned runtime joined diagnostic")
			os.Exit(0)
		case "await-ready-child":
			// The closed control pipe stops the child before and after READY.
			go func() {
				io.Copy(io.Discard, os.Stdin)
				os.Exit(0)
			}()
			if err := os.WriteFile(os.Args[5]+".started", nil, 0o600); err != nil {
				os.Exit(18)
			}
			for {
				if _, err := os.Stat(os.Args[5]); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			fmt.Print("READY 1\n")
			select {}
		case "rm-test-child":
			fmt.Print("READY 1\n")
			if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
				os.Exit(3)
			}
			if err := os.WriteFile(os.Args[5], []byte("closed on EOF"), 0o600); err != nil {
				os.Exit(4)
			}
			os.Exit(0)
		case "owned-launch-child":
			// application_owned_launch_supervised_windows_test.go
			ownedLaunchSupervisedChild(os.Args[5])
		case "owned-app":
			ownedAppTestChild(os.Args[5])
		case "owned-launcher-with-child":
			// application_owned_launch_turn_windows_test.go
			ownedLauncherWithChild(os.Args[5])
		case "restart-child":
			if err := os.WriteFile(filepath.Join(os.Args[5], fmt.Sprintf("child-%d", os.Getpid())), nil, 0o600); err != nil {
				os.Exit(4)
			}
			fmt.Print("READY 1\n")
			io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		case "moved-read-child":
			// application_agent_moved_read_windows_test.go moves this image
			// aside, then asks for one enrollment read over os.Args[5].
			os.Exit(movedEnrollmentReadChild(os.Args[5]))
		}
	}
	setFixtureDeadline()
	selectShard()
	os.Exit(withInstalledStoresPinned(func() int { return personfolders.Main(knownfolders.Pinned(m)) }))
}

func TestInstalledRuntimeDiagnosticsPreserveReadinessAndStartupFailure(t *testing.T) {
	for _, mode := range []string{"diagnostic-child", "diagnostic-failure"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host.log")
			log := openHostLogAt(path)
			defer log.Close()
			o := installedRuntimeOptions(log)
			if o.Stderr != log.file || o.Stderr == nil {
				t.Fatal("installed runtime did not retain the host diagnostics file")
			}
			o.Executable, o.Args = os.Args[0], []string{mode, "unused"}
			loadBoundRuntime(t, &o)
			h, err := runtimehost.Start(context.Background(), o)
			if mode == "diagnostic-child" {
				if err != nil {
					t.Fatal(err)
				}
				if err = h.Close(); err != nil {
					t.Fatal(err)
				}
				if err = h.Wait(); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || h != nil {
				if h != nil {
					h.Close()
				}
				t.Fatal("startup failure was accepted", err)
			}
			body, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(body), "owned runtime startup diagnostic") {
				t.Fatalf("startup diagnostic lost: %q, %v", body, err)
			}
			if mode == "diagnostic-child" && !strings.Contains(string(body), "owned runtime joined diagnostic") {
				t.Fatalf("diagnostics file did not survive child join: %q", body)
			}
		})
	}
}

func TestInstalledRuntimeWithoutDiagnosticsKeepsReadiness(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "parent-file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unavailable := openHostLogAt(filepath.Join(blocked, "host.log"))
	if unavailable.file != nil {
		t.Fatal("log unexpectedly opened below a regular file")
	}
	for _, log := range []*hostLog{nil, {}, unavailable} {
		if log != nil {
			defer log.Close()
		}
		o := installedRuntimeOptions(log)
		// This case also covers the ordinary unavailable-log representation.
		if log == nil || log.file == nil {
			if o.Stderr != nil {
				t.Fatal("invented diagnostics sink")
			}
		}
		o.Executable, o.Args = os.Args[0], []string{"diagnostic-child", "unused"}
		loadBoundRuntime(t, &o)
		h, err := runtimehost.Start(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if err = h.Close(); err != nil {
			t.Fatal(err)
		}
		if err = h.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestInstalledRuntimeReadinessFollowsTheCaller starts the installed runtime
// options with a child that is not ready: once the child runs, the caller's
// context alone ends the wait, and a later start under a live context waits
// until the child is ready.
func TestInstalledRuntimeReadinessFollowsTheCaller(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "ready")
	start := func(ctx context.Context) (*runtimehost.Host, error) {
		o := installedRuntimeOptions(nil)
		if o.StartupTimeout != 0 {
			t.Errorf("installed runtime sets its own readiness limit %s", o.StartupTimeout)
		}
		bound := o
		loadBoundRuntime(t, &bound)
		o.ShutdownTimeout, o.ForceTimeout = bound.ShutdownTimeout, bound.ForceTimeout
		o.Executable, o.Args = os.Args[0], []string{"await-ready-child", gate}
		return runtimehost.Start(ctx, o)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		h, err := start(ctx)
		if h != nil {
			h.Close()
		}
		done <- err
	}()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(gate + ".started"); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("start ended by %v before its child ran", err)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-poll.C:
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("start ended by %v, want the caller's cancellation", err)
	}
	go func() {
		h, err := start(t.Context())
		if err == nil {
			err = h.Close()
		}
		done <- err
	}()
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// loadBoundRuntime gives the child's start, its join and its forced stop
// a third each of the test's remaining time. The installed host's own
// bounds suit an idle machine; under parallel test load the child starts,
// exits and is signalled later.
func loadBoundRuntime(t *testing.T, o *runtimehost.Options) {
	t.Helper()
	bound := 10 * time.Minute
	if end, ok := t.Deadline(); ok {
		bound = time.Until(end) * 19 / 20
	}
	o.StartupTimeout, o.ShutdownTimeout, o.ForceTimeout = bound/3, bound/3, bound/3
}

func helperChildPlan(t *testing.T, mode, argument string, onReady func(runtimeChild)) hostPlan {
	return hostPlan{
		start: func(ctx context.Context) (runtimeChild, error) {
			h, err := runtimehost.Start(ctx, runtimehost.Options{Executable: os.Args[0], Args: []string{mode, argument}, StartupTimeout: hostTestStartupTimeout, ShutdownTimeout: hostTestShutdownTimeout, ForceTimeout: hostTestForceTimeout})
			if err != nil {
				return nil, err
			}
			if onReady != nil {
				onReady(h)
			}
			return h, nil
		},
	}
}

// TestHostRestartHelper is the host process of TestHostReplacesAKilledChild.
func TestHostRestartHelper(t *testing.T) {
	directory := os.Getenv("OA_HOST_RESTART_HELPER")
	if directory == "" {
		return
	}
	log := openHostLogAt(filepath.Join(directory, "host.log"))
	defer log.Close()
	plan := helperChildPlan(t, "restart-child", directory, nil)
	plan.logf = log.logf
	if err := runUserHost(context.Background(), plan, registerForRestart, log); err != nil {
		t.Fatal(err)
	}
}

func waitForFile(t *testing.T, directory string, within time.Duration, accept func(name string) bool) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		entries, _ := os.ReadDir(directory)
		for _, entry := range entries {
			if accept(entry.Name()) {
				return entry.Name()
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no matching file in %s within %s", directory, within)
		}
		time.Sleep(hostTestFilePollInterval)
	}
}

// A real host process registers for restart before its child is ready, and a
// killed child is replaced after the first backoff delay while the host
// process stays the same.
func TestHostReplacesAKilledChildAndRegistersForRestart(t *testing.T) {
	directory := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=^TestHostRestartHelper$", "-test.timeout=60s")
	command.Env = append(os.Environ(), "OA_HOST_RESTART_HELPER="+directory)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	hostPID := command.Process.Pid
	exited := make(chan struct{})
	go func() { command.Wait(); close(exited) }()
	t.Cleanup(func() {
		command.Process.Kill()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
		}
	})
	first := waitForFile(t, directory, 15*time.Second, func(name string) bool { return strings.HasPrefix(name, "child-") })
	firstPID, _ := strconv.Atoi(strings.TrimPrefix(first, "child-"))

	host, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ|windows.SYNCHRONIZE, false, uint32(hostPID))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(host)
	line, flags, err := restartSettings(host)
	if err != nil {
		t.Fatal(err)
	}
	if line != oasetup.HostRestartCommand || flags != oasetup.RestartNoCrash|oasetup.RestartNoHang|oasetup.RestartNoReboot {
		t.Fatalf("registered restart %q flags %#x", line, flags)
	}

	child, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(firstPID))
	if err != nil {
		t.Fatal(err)
	}
	killed := time.Now()
	if err := windows.TerminateProcess(child, 9); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(child)
	replacementDeadline := hostTestForceTimeout + hostRestartDelays[0] + hostTestStartupTimeout + hostTestFilePollInterval
	second := waitForFile(t, directory, replacementDeadline, func(name string) bool { return strings.HasPrefix(name, "child-") && name != first })
	replaced := time.Since(killed)
	if state, err := windows.WaitForSingleObject(host, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("host process %d ended when its child was killed", hostPID)
	}
	t.Logf("child %s replaced by %s after %s; host pid %d unchanged", first, second, replaced, hostPID)
	log, _ := os.ReadFile(filepath.Join(directory, "host.log"))
	if !bytes.Contains(log, []byte("restart 1 of 3 in 2s")) {
		t.Fatalf("host log does not record the restart:\n%s", log)
	}
	if replaced < hostRestartDelays[0] || replaced > replacementDeadline {
		t.Fatalf("replacement after %s, want the %s backoff within the %s cleanup, startup and observation bound", replaced, hostRestartDelays[0], replacementDeadline)
	}
}

// TestRestartManagerHelper is the host process a real RmShutdown ends.
func TestRestartManagerHelper(t *testing.T) {
	directory := os.Getenv("OA_HOST_RM_HELPER")
	if directory == "" {
		return
	}
	plan := helperChildPlan(t, "rm-test-child", filepath.Join(directory, "child-closed"), func(runtimeChild) {
		os.WriteFile(filepath.Join(directory, "ready"), nil, 0o600)
	})
	if err := runUserHost(context.Background(), plan, registerForRestart, &hostLog{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, "child-closed")); err != nil {
		t.Fatalf("contained child did not close normally: %v", err)
	}
	os.WriteFile(filepath.Join(directory, "parent-closed"), []byte("graceful"), 0o600)
}

func TestHostServiceReportsComponentFailureToTheSCM(t *testing.T) {
	statuses := make(chan svc.Status, 4)
	failure := errors.New("runtime failed 4 times in a row")
	specific, code := hostService{run: func(context.Context) error { return failure }}.Execute([]string{oasetup.HostServiceName}, make(chan svc.ChangeRequest), statuses)
	close(statuses)
	var states []svc.State
	for s := range statuses {
		states = append(states, s.State)
	}
	if !specific || code == 0 || !reflect.DeepEqual(states, []svc.State{svc.StartPending, svc.Running}) {
		t.Fatalf("specific=%v code=%d states=%v", specific, code, states)
	}
}

func TestHostServiceRefusesDuringUpgradeAfterRunning(t *testing.T) {
	statuses := make(chan svc.Status, 4)
	ran := false
	h := hostService{guard: func() error { return errors.New("an upgrade of this installation is in progress") },
		run: func(context.Context) error { ran = true; return nil }}
	specific, code := h.Execute([]string{oasetup.HostServiceName}, make(chan svc.ChangeRequest), statuses)
	close(statuses)
	var states []svc.State
	for s := range statuses {
		states = append(states, s.State)
	}
	if !specific || code != 1 || ran || !reflect.DeepEqual(states, []svc.State{svc.StartPending, svc.Running}) {
		t.Fatalf("specific=%v code=%d ran=%v states=%v", specific, code, ran, states)
	}
}

func TestHostServiceAnswersStopAndInterrogate(t *testing.T) {
	requests := make(chan svc.ChangeRequest)
	statuses := make(chan svc.Status)
	stopped := make(chan struct{})
	ended := make(chan [2]any, 1)
	h := hostService{run: func(ctx context.Context) error { <-ctx.Done(); close(stopped); return nil }}
	go func() {
		specific, code := h.Execute([]string{oasetup.HostServiceName}, requests, statuses)
		ended <- [2]any{specific, code}
		close(statuses)
	}()
	if (<-statuses).State != svc.StartPending || (<-statuses).State != svc.Running {
		t.Fatal("startup statuses")
	}
	want := svc.Status{State: svc.Running, Accepts: svc.AcceptStop, CheckPoint: 7}
	requests <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: want}
	if got := <-statuses; got != want {
		t.Fatalf("interrogate answered %+v", got)
	}
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	if got := (<-statuses).State; got != svc.StopPending {
		t.Fatalf("status after stop %v", got)
	}
	select {
	case result := <-ended:
		if result[0].(bool) || result[1].(uint32) != 0 {
			t.Fatalf("stop result %v", result)
		}
	case <-time.After(2 * oasetup.HostStopWait):
		t.Fatal("stop did not end Execute")
	}
	<-stopped
	for range statuses {
	}
}

func TestHostStartupDiagnosticsRecordTokenElevation(t *testing.T) {
	line := hostStartupDiagnostics("service")
	elevated := windows.GetCurrentProcessToken().IsElevated()
	for _, want := range []string{"mode=service", fmt.Sprintf("pid=%d", os.Getpid()), fmt.Sprintf("TokenElevation=%v", elevated), "TokenElevationType="} {
		if !strings.Contains(line, want) {
			t.Fatalf("diagnostics %q lack %q", line, want)
		}
	}
	if strings.Contains(line, "TokenElevationType=unknown") {
		t.Fatalf("elevation type unread: %q", line)
	}
}

func TestHostLogKeepsOneGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host", "host.log")
	log := openHostLogAt(path)
	log.logf("first")
	log.Close()
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), hostLogLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	log = openHostLogAt(path)
	log.logf("after rotation")
	log.Close()
	current, _ := os.ReadFile(path)
	previous, err := os.Stat(path + ".1")
	if err != nil || previous.Size() != hostLogLimit+1 || !bytes.Contains(current, []byte("after rotation")) || len(current) > 200 {
		t.Fatalf("current=%q previous=%v err=%v", current, previous, err)
	}
}

// The windowless link has no standard handles; its output goes to the host log.
func TestWindowlessOutputGoesToTheHostLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host", "host.log")
	if file := outputWithoutConsole(os.Stdout, path); file != nil {
		file.Close()
		t.Fatal("a working stdout was redirected")
	}
	closed, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	file := outputWithoutConsole(closed, path)
	if file == nil {
		t.Fatal("an unusable stdout was not redirected")
	}
	fmt.Fprintln(file, "runtime ready")
	file.Close()
	if data, _ := os.ReadFile(path); string(data) != "runtime ready\n" {
		t.Fatalf("host log %q", data)
	}
}

func TestWindowlessImageIsRequired(t *testing.T) {
	root := t.TempDir()
	self := func() (string, error) { return filepath.Join(root, "openabstractions.exe"), nil }
	if _, err := windowlessImage(self, os.Stat); err == nil || !strings.Contains(err.Error(), oasetup.WindowlessName) {
		t.Fatalf("missing twin accepted: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, oasetup.WindowlessName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := windowlessImage(self, os.Stat); err == nil {
		t.Fatal("a directory accepted as the windowless image")
	}
	other := t.TempDir()
	twin := filepath.Join(other, oasetup.WindowlessName)
	os.WriteFile(twin, nil, 0o600)
	got, err := windowlessImage(func() (string, error) { return filepath.Join(other, "openabstractions.exe"), nil }, os.Stat)
	if err != nil || got != twin {
		t.Fatalf("twin %q err=%v", got, err)
	}
	if line := oasetup.HostServiceCommand(`C:\Program Files\OpenAbstractions\tools\openabstractionsw.exe`); line != `"C:\Program Files\OpenAbstractions\tools\openabstractionsw.exe" serve supervisor --service` {
		t.Fatalf("registered command %q", line)
	}
}
