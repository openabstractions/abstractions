package oasetup

import (
	"fmt"
	"io"
)

// AlreadyReported marks an error whose command has already printed its own
// complete message to diagnostics. This program's single outer dispatch
// prints every other returned error once, prefixed "openabstractions: "; a
// command wraps its error in alreadyReported to keep that dispatch from
// printing a second, redundant copy.
type AlreadyReported struct{ Err error }

func (a *AlreadyReported) Error() string { return a.Err.Error() }

func (a *AlreadyReported) Unwrap() error { return a.Err }

// CommandMistake is the two-line shape a "which command" mistake prints:
// naming (an unknown command, a missing one, a missing subcommand) and how
// to list the commands that were available. helpCmd is the full command
// line that prints them, such as `openabstractions --help` or
// `openabstractions jobs --help`.
func CommandMistake(diagnostics io.Writer, problem, helpCmd string) error {
	return WriteMistake(diagnostics, fmt.Errorf("%s", problem),
		fmt.Sprintf("openabstractions: %s\n", problem),
		fmt.Sprintf("Run %q for the commands.\n", helpCmd))
}

// WriteMistake marks a mistake reported only after every diagnostic line was
// written. A failed write leaves the error unmarked for the outer dispatcher.
func WriteMistake(diagnostics io.Writer, problem error, lines ...string) error {
	for _, line := range lines {
		n, err := io.WriteString(diagnostics, line)
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return &ExitError{ExitUsage, fmt.Errorf("%w (diagnostic write: %w)", problem, err)}
		}
	}
	return &ExitError{ExitUsage, &AlreadyReported{problem}}
}

// ContainsHelp reports whether args asks for help anywhere in it, not only
// in the first position: requested help always goes to stdout, wherever the
// caller put --help, -h or help among the other flags and arguments.
func ContainsHelp(args []string) bool {
	for _, a := range args {
		if IsHelp(a) {
			return true
		}
	}
	return false
}
