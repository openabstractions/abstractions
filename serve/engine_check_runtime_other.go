//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

type execCheckRuntime struct{ cmd *exec.Cmd }

func (p execCheckRuntime) pid() int    { return p.cmd.Process.Pid }
func (p execCheckRuntime) wait() error { return p.cmd.Wait() }

// kill ends the runtime's process group: the runtime and every process it
// started that kept the group.
func (p execCheckRuntime) kill() error { return syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) }

// startCheckRuntimeProcess starts the check's runtime as its child in a
// process group of its own, which an interrupt at the terminal does not
// reach: the check stops it. The runtime ends when its control pipe closes,
// which this process's exit does too. It returns the write end of that pipe
// and the read end of the runtime's standard output.
func startCheckRuntimeProcess(_ context.Context, program string, args []string, stderr *os.File) (_ checkRuntimeProcess, control, output *os.File, err error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	defer inR.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		inW.Close()
		return nil, nil, nil, err
	}
	defer outW.Close()
	cmd := exec.Command(program, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		inW.Close()
		outR.Close()
		return nil, nil, nil, err
	}
	return execCheckRuntime{cmd}, inW, outR, nil
}
