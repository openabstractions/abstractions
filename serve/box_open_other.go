//go:build !windows

package main

import (
	"context"
	"io"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// boxLaunch is one start of an app in its box; boxes run on Windows alone.
type boxLaunch struct {
	app, title, workspace, program  string
	args, readExecute               []string
	state, endpoint, runtimeProgram string
	newWindow                       bool
	relaunch                        []string
	guest                           func(ctx context.Context, base []string, values boxValues) ([]string, error)
	launchFiles, seeds              []string
}

func startBoxLaunch(boxLaunch, io.Writer, io.Writer) error { return sandbox.ErrUnsupported }
