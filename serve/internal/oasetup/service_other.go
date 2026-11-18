//go:build !windows

package oasetup

import (
	"errors"
	"io"
)

// serviceOffWindows says why no service command runs here.
const serviceOffWindows = "service begin-upgrade|end-upgrade|start|upgrade-check are Windows Installer actions"

// Only the Windows installer holds an upgrade exclusion; Linux and macOS
// packages hand the runtime to systemd and launchd. Help answers with the
// same sentence on stdout.
func ServiceCommand(args []string, output, diagnostics io.Writer) error {
	if ContainsHelp(args) {
		_, err := io.WriteString(output, serviceOffWindows+"\n")
		return err
	}
	if len(args) == 0 {
		return CommandMistake(diagnostics, "service: a command is required", "openabstractions service --help")
	}
	return &ExitError{Code: ExitUsage, Err: errors.New(serviceOffWindows)}
}
