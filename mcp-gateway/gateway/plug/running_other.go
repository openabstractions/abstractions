//go:build !windows

package plug

import "context"

// ProgramRunning cannot tell outside Windows.
func ProgramRunning(context.Context, string) (bool, error) { return false, ErrUnavailable }
