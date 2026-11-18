package main

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

type windowsCheckRuntime struct{ child *supervision.Process }

func (p windowsCheckRuntime) pid() int { return p.child.PID() }
func (p windowsCheckRuntime) wait() error {
	_, err := p.child.Wait()
	return err
}
func (p windowsCheckRuntime) kill() error { return p.child.Stop() }

// startCheckRuntimeProcess starts the check's runtime in a job of its own,
// which Windows ends with every process in it when this process exits, as
// the installed supervisor starts its runtime (runtimehost). It returns the
// write end of the runtime's control pipe and the read end of its standard
// output.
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
	child, err := supervision.Start(ctx, supervision.Options{Executable: program, Args: args, Stdin: inR, Stdout: outW, Stderr: stderr,
		ForceTimeout: 10 * time.Second})
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, nil, nil, err
	}
	return windowsCheckRuntime{child}, inW, outR, nil
}

// linkCrossesDrives reports a hard link Windows refused because its two
// names lie on different volumes (ERROR_NOT_SAME_DEVICE).
func linkCrossesDrives(err error) bool {
	return errors.Is(err, syscall.Errno(17))
}
