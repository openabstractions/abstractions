//go:build !windows

package oasetup

import (
	"errors"
	"io"
)

// hostOffWindows says why no host command runs here.
const hostOffWindows = "host register|unregister writes the Windows per-user service template; this platform registers its runtime through its own service manager"

// HostCommand answers help with hostOffWindows on stdout and refuses every
// other command with it.
func HostCommand(args []string, output, diagnostics io.Writer) error {
	if ContainsHelp(args) {
		_, err := io.WriteString(output, hostOffWindows+"\n")
		return err
	}
	if len(args) == 0 {
		return CommandMistake(diagnostics, "host: a command is required", "openabstractions host --help")
	}
	return &ExitError{Code: ExitUsage, Err: errors.New(hostOffWindows)}
}
