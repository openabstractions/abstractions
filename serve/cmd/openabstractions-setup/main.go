// openabstractions-setup is the program Windows Installer and Setup run as
// their custom actions: the MSI's Binary table and Setup's early upgrade
// package carry it. Its service and host commands are the installed
// runtime's own, from the shared package oasetup, so it reaches none of the
// runtime's services. It holds no OA authority: it is never installed, and
// no OA service admits it as a caller.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

const usage = `Usage: openabstractions-setup service|host <command>

The installer's own actions: the upgrade exclusion, program checks, the
service template and sandbox cleanup. openabstractions-setup service --help
and openabstractions-setup host --help list them. The installed
openabstractions.exe runs the same commands.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, output, diagnostics io.Writer) int {
	var err error
	switch {
	case len(args) >= 1 && args[0] == "service":
		err = oasetup.ServiceCommand(args[1:], output, diagnostics)
	case len(args) >= 1 && args[0] == "host":
		err = oasetup.HostCommand(args[1:], output, diagnostics)
	case len(args) == 1 && oasetup.IsHelp(args[0]):
		_, err = io.WriteString(output, usage)
	default:
		err = oasetup.CommandMistake(diagnostics, "openabstractions-setup runs only service and host commands", "openabstractions-setup --help")
	}
	return exitCode(err, diagnostics)
}

// exitCode is a command's process exit status. A command that printed its
// own message gets no second line.
func exitCode(err error, diagnostics io.Writer) int {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var marked *oasetup.AlreadyReported
	if !errors.As(err, &marked) {
		fmt.Fprintln(diagnostics, "openabstractions-setup:", err)
	}
	var exit *oasetup.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return oasetup.ExitUnclassified
}
