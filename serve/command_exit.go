package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

// The runtime (main.go) and the setup program (setup_main.go) are two links
// of this one package and end a command the same way.

// complain writes a last diagnostic ahead of an exit status that already
// reports the failure; it is where a failed diagnostic write ends. Inside a
// runtime whose store is open it is a WARN record of the runtime
// (runtime_diagnostics.go); otherwise a host log line on standard error.
func complain(v ...any) {
	runtimeWarning(strings.TrimSuffix(fmt.Sprintln(v...), "\n"))
}

// exitOnFailure ends the process with the status a failed command carries.
// A command that already printed its own complete message (reported) gets
// no second, redundant "openabstractions: <err>" line; every other command's
// error still gets that one line, the only place it appears.
func exitOnFailure(err error) {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	if !reported(err) {
		complain("openabstractions:", err)
	}
	os.Exit(exitStatus(err))
}
