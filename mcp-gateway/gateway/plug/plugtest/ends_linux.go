package plugtest

import (
	"os/exec"
	"syscall"
)

// endsWith has the kernel kill cmd's process when this process ends.
func endsWith(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	return nil
}
