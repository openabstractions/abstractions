//go:build !windows && !linux

package plug

import "context"

// ProgramRunning cannot tell outside Windows and Linux.
func ProgramRunning(context.Context, string) (bool, error) { return false, ErrUnavailable }
