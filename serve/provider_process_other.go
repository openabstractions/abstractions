//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

type commandChild struct {
	cmd *exec.Cmd
	// instance is the child's whole process identity: on darwin its
	// pidversion names the instance and StartTime is descriptive (ID-M8).
	instance identity.Process
}

func providerChildIdentity(providerChild) *providerChildServer { return nil }

// startProviderChild starts program with env as its whole environment,
// stdout and stderr as its standard output and error, the crash files and
// the runtime leaf; a nil file leaves that stream unconnected, and a nil
// leaf hands none. On Linux the child's PR_SET_PDEATHSIG (identity
// watchParent) fires when the OS thread that started it exits. The runtime
// ends no OS thread on Linux: no goroutine returns while locked to its
// thread, and no Linux path calls runtime.LockOSThread.
func startProviderChild(program string, args, env []string, stdout, stderr *os.File, crash *crashLaunch, leaf *providerLeaf) (providerChild, error) {
	cmd := exec.Command(program, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(slices.Clone(env), leaf.pass(crash)...)
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	crash.command(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	child := &commandChild{cmd: cmd}
	// Keep the owned child for Wait if the identity lookup fails. A zero
	// start time requires callers to refuse occurrence-bound requests.
	if instance, err := identity.ProcessInstance(cmd.Process); err == nil {
		child.instance = instance
	}
	return child, nil
}
func (p *commandChild) PID() int             { return p.cmd.Process.Pid }
func (p *commandChild) StartTime() time.Time { return p.instance.StartTime }

// Process is the child's process instance as identity read it at start.
func (p *commandChild) Process() identity.Process { return p.instance }
func (p *commandChild) Stop() error {
	if p.cmd.Process == nil {
		return nil
	}
	pid := p.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(providerForceTimeout)
	for time.Now().Before(deadline) {
		if groupGone(pid, syscall.Kill(-pid, 0)) {
			return nil
		}
		time.Sleep(time.Until(deadline) / 200)
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !groupGone(pid, err) {
		return err
	}
	return nil
}

// groupGone reports whether a signal to the child's process group found
// nothing left to stop. macOS answers EPERM, not ESRCH, for a group whose
// members have all exited and wait only to be reaped; it answers EPERM too
// while a member of another account runs, so an EPERM counts only when the
// system lists no running member (groupHasRunningMember).
func groupGone(pgid int, err error) bool {
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if !errors.Is(err, syscall.EPERM) {
		return false
	}
	running, known := groupHasRunningMember(pgid)
	return known && !running
}
func (p *commandChild) Wait() (int, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}
