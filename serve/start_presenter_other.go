//go:build !windows

package main

import (
	"context"
	"io"
)

// startedPresenter starts nothing: the user units keep the presenter.
func startedPresenter(context.Context, io.Writer, io.Writer) error { return nil }

// desktopShellElevated is false where OA starts no Presenter through a
// desktop shell.
func desktopShellElevated() bool { return false }
