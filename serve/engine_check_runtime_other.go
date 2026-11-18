//go:build !windows

package main

import (
	"context"
	"os"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

type supervisedCheckRuntime struct{ p *supervision.Process }

func (r supervisedCheckRuntime) pid() int { return r.p.PID() }

func (r supervisedCheckRuntime) wait() error {
	_, err := r.p.Wait()
	return err
}

// kill ends the runtime's process group: the runtime and every process it
// started that kept the group.
func (r supervisedCheckRuntime) kill() error { return r.p.Stop() }

// startCheckRuntimeProcess starts the check's runtime as a supervised
// process group of its own, which an interrupt at the terminal
// does not reach: the check stops it, and the group's keeper ends it when
// this process ends. It returns the write end of the runtime's control
// pipe and the read end of its standard output.
func startCheckRuntimeProcess(ctx context.Context, program string, args []string, stderr *os.File) (_ checkRuntimeProcess, control, output *os.File, err error) {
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
	p, err := supervision.Start(ctx, supervision.Options{
		Executable: program, Args: args, Env: os.Environ(),
		Stdin: inR, Stdout: outW, Stderr: stderr,
	})
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, nil, nil, err
	}
	return supervisedCheckRuntime{p}, inW, outR, nil
}

// linkCrossesDrives reports a hard link refused because its two names lie
// on different file systems; syscall.EXDEV says so on these systems.
func linkCrossesDrives(err error) bool { return false }
