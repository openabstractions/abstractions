package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
)

// exitRow is one row of the table.
type exitRow struct {
	code    int
	word    string
	meaning string
}

// exitTable lists every code the binary exits with, in order.
var exitTable = []exitRow{
	{oasetup.ExitDone, "done", "take the result"},
	{oasetup.ExitNotNow, "not now", "unavailable; run the same command again later"},
	{oasetup.ExitUsage, "misuse", "fix the command line; nothing was attempted"},
	{oasetup.ExitRefused, "refused", "change the request or stop; running it again is pointless"},
	{oasetup.ExitUnknown, "unknown", "the outcome is uncertain; find out before deciding"},
	{oasetup.ExitFailed, "failed", "the command ended without the result"},
	{oasetup.ExitWaiting, "still waiting", "the wait ended before the result; the work continues"},
	{oasetup.ExitStartAgain, "start again", "run the same command again now; a fresh process takes up what this one could not"},
	{oasetup.ExitInterrupted, "interrupted", "stopped by an interrupt; the work continues"},
}

// exitTableUsage is the table as the top-level help prints it.
func exitTableUsage() string {
	var b strings.Builder
	b.WriteString("Exit codes of every command:\n")
	for _, row := range exitTable {
		fmt.Fprintf(&b, "  %-4d %-14s %s\n", row.code, row.word, row.meaning)
	}
	b.WriteString("run and box open exit with the application's own code once it ran.\n")
	return b.String()
}

// exitStatus is a failed command's process exit status: an exitError's own
// code, otherwise the table's not now.
func exitStatus(err error) int {
	var exit *oasetup.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return oasetup.ExitUnclassified
}

// failedOtherwise gives an error that names no code the table's failed, for
// a command whose remaining failures the table calls failed (start).
func failedOtherwise(err error) error {
	var exit *oasetup.ExitError
	if err == nil || errors.Is(err, flag.ErrHelp) || errors.As(err, &exit) {
		return err
	}
	return &oasetup.ExitError{Code: oasetup.ExitFailed, Err: err}
}
