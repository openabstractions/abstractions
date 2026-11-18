package oasetup

import (
	"fmt"

	"os"

	"path/filepath"

	"time"
)

const (
	HostServiceName    = "OpenAbstractionsSupervisor"
	hostServiceDisplay = "OpenAbstractions supervisor"
	WindowlessName     = "openabstractionsw.exe"

	// The SCM kills a service that has not answered a stop within its wait
	// hint. The child's graceful and forced budgets fit inside it.
	HostStopWait = 10 * time.Second
	// runtimeShutdownWait is how long the supervisor waits for its child to
	// stop on its own before forcing it. The child's job drain fits inside
	// it (RUN-U3).
	RuntimeShutdownWait = 5 * time.Second
	RuntimeForceWait    = 2 * time.Second

	RestartNoCrash  = 0x1
	RestartNoHang   = 0x2
	RestartNoReboot = 0x8
	// hostRestartFlags restarts the host only after an update ended it.
	HostRestartFlags = RestartNoCrash | RestartNoHang | RestartNoReboot
	// hostRestartCommand is what Windows appends to the image path.
	HostRestartCommand = "serve supervisor"
)

// consoleImage is openabstractions.exe beside this program: the image the
// per-user service template runs.
func consoleImage(executable func() (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	c := filepath.Join(filepath.Dir(exe), UpgradeConsoleProgram)
	info, err := stat(c)
	if err != nil {
		return "", fmt.Errorf("%s is not beside %s: %w", UpgradeConsoleProgram, filepath.Base(exe), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s beside %s is not a regular file", UpgradeConsoleProgram, filepath.Base(exe))
	}
	return c, nil
}
