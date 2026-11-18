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

func startBoxLaunch(boxLaunch, io.Writer, io.Writer) error { return errBoxWindowsOnly{} }

// errBoxWindowsOnly is the plain answer to a box start on this system; it
// is sandbox.ErrUnsupported to callers that test for it.
type errBoxWindowsOnly struct{}

func (errBoxWindowsOnly) Error() string {
	return "Boxes run on Windows only. On this computer the app runs without a box."
}

func (errBoxWindowsOnly) Unwrap() error { return sandbox.ErrUnsupported }
