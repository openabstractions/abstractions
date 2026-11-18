package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// runConnectionRemove starts the admitted image once in the runtime's own
// unelevated desktop session with args and waits for it to end. A run that
// outlives ctx is stopped through its job and counts as failed. It closes
// the held image after the start.
func runConnectionRemove(ctx context.Context, image ownedApplicationImage, binding ownedApplicationBinding, args []string) error {
	defer func() {
		if image.close != nil {
			_ = image.close()
		}
	}()
	if err := image.admit(ctx); err != nil {
		return err
	}
	if err := ownedApplicationLaunchContext(binding); err != nil {
		return err
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	stderr := &removeOutput{}
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(stderr, errRead); errRead.Close(); close(copied) }()
	// The held image is checked again immediately before the one start.
	err = image.admit(ctx)
	var process *supervision.RetainedProcess
	if err == nil {
		process, err = supervision.StartRetained(ctx, supervision.Options{Executable: image.program, Args: args, Dir: filepath.Dir(image.program), Env: image.env, Stderr: errWrite})
	}
	errWrite.Close()
	if err != nil {
		<-copied
		return err
	}
	type exit struct {
		code int
		err  error
	}
	ended := make(chan exit, 1)
	go func() { code, err := process.Wait(); ended <- exit{code, err} }()
	select {
	case e := <-ended:
		<-copied
		process.Release()
		if e.err != nil {
			return e.err
		}
		if e.code != 0 {
			return removeExitError(e.code, stderr, image.program)
		}
		return nil
	case <-ctx.Done():
		stopErr := process.Stop()
		<-ended
		<-copied
		process.Release()
		return errors.Join(errors.New("integration: the removal did not end in time and was stopped"), ctx.Err(), stopErr)
	}
}
