//go:build oasetup

package main

import (
	"io"
	"os"
)

// openabstractions-setup is the program Windows Installer and Setup run as
// their custom actions: the MSI's Binary table and Setup's early upgrade
// package carry it. It is this package linked with the oasetup tag, so its
// commands are the runtime's own `service` and `host` commands, the same
// code, and the linker keeps only what they reach. It holds no OA authority:
// it is never installed, and no OA service admits it as a caller.

const setupProgramUsage = `Usage: openabstractions-setup service|host <command>

The installer's own actions: the upgrade exclusion, program checks, the
service template and sandbox cleanup. openabstractions-setup service --help
and openabstractions-setup host --help list them. The installed
openabstractions.exe runs the same commands.
`

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "service":
			exitOnFailure(serviceCommand(os.Args[2:], os.Stdout, os.Stderr))
			return
		case "host":
			exitOnFailure(hostCommand(os.Args[2:], os.Stdout, os.Stderr))
			return
		}
	}
	if len(os.Args) == 2 && isHelp(os.Args[1]) {
		_, err := io.WriteString(os.Stdout, setupProgramUsage)
		exitOnFailure(err)
		return
	}
	exitOnFailure(commandMistake(os.Stderr, "openabstractions-setup runs only service and host commands", "openabstractions-setup --help"))
}
