//go:build !windows && !linux

package plugtest

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// endsGuardVariable makes this program the guard of a test process: it reads
// its standard input until the test process ends, then kills its own process
// group.
const endsGuardVariable = "OA_PLUGTEST_ENDS_GUARD"

var (
	endsGuardOnce sync.Once
	endsGuardPgid int
	endsGuardErr  error
	// endsGuardPipe is the write end of the guard's standard input. Nothing
	// writes to it or closes it: it closes when this process ends.
	endsGuardPipe *os.File
)

func init() {
	if os.Getenv(endsGuardVariable) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = syscall.Kill(0, syscall.SIGKILL)
		os.Exit(1)
	}
}

// endsWith starts, once, a guard process that leads a process group of its
// own and kills that group when this process ends, also when it is killed.
// cmd joins the guard's group, and so does every program it starts.
func endsWith(cmd *exec.Cmd) error {
	endsGuardOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			endsGuardErr = err
			return
		}
		read, write, err := os.Pipe()
		if err != nil {
			endsGuardErr = err
			return
		}
		guard := exec.Command(self, "-test.run=^$")
		guard.Env = append(os.Environ(), endsGuardVariable+"=1")
		guard.Stdin = read
		guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := guard.Start(); err != nil {
			_ = read.Close()
			_ = write.Close()
			endsGuardErr = err
			return
		}
		_ = read.Close()
		endsGuardPipe = write
		endsGuardPgid = guard.Process.Pid
		go func() { _ = guard.Wait() }()
	})
	if endsGuardErr != nil {
		return endsGuardErr
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = endsGuardPgid
	return nil
}
