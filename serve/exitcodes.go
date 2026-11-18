package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

// The exit-code table of the openabstractions binary (RUN-E2, ruling 24 of
// RULINGS-2026-11-24-backlog-batch). Its numbers are DL-E9's, extended with
// failed and still waiting. Every command exits with one of these codes and
// gives it this meaning; each help page's "Exit codes:" paragraph names a
// code by its word here (TestEveryHelpExitCodeComesFromTheTable).
const (
	exitDone        = 0   // done
	exitNotNow      = 1   // not now: unavailable, try later
	exitUsage       = 2   // misuse: fix the command line; nothing was attempted
	exitRefused     = 3   // refused: change the request or stop
	exitUnknown     = 4   // unknown: the outcome is uncertain; find out first
	exitFailed      = 5   // failed: ended without the result
	exitWaiting     = 6   // still waiting: the budget ran out or the result is not ready
	exitInterrupted = 130 // interrupted: 128 + SIGINT
)

// exitRow is one row of the table.
type exitRow struct {
	code    int
	word    string
	meaning string
}

// exitTable lists every code the binary exits with, in order.
var exitTable = []exitRow{
	{exitDone, "done", "take the result"},
	{exitNotNow, "not now", "unavailable; run the same command again later"},
	{exitUsage, "misuse", "fix the command line; nothing was attempted"},
	{exitRefused, "refused", "change the request or stop; running it again is pointless"},
	{exitUnknown, "unknown", "the outcome is uncertain; find out before deciding"},
	{exitFailed, "failed", "the command ended without the result"},
	{exitWaiting, "still waiting", "the wait ended before the result; the work continues"},
	{exitInterrupted, "interrupted", "stopped by an interrupt; the work continues"},
}

// The names commands use, each one row of the table.
const (
	exitNotResolved        = exitNotNow  // no runtime resolved, a transport failure, an output error
	exitUnavailable        = exitNotNow  // the contract's unavailable: repeat the same command later
	exitRefusedCall        = exitRefused // forbidden, invalid, key_conflict, unsupported, an absent id
	exitEnded              = exitFailed  // the work ended failed or cancelled
	exitUncertain          = exitUnknown // the contract's unknown: acceptance or observation uncertain
	exitUpgradeInProgress  = exitNotNow  // an installer holds the upgrade exclusion (RUN-U1)
	exitVirtualizedProfile = exitRefused // a packaged app's private copy of AppData (RUN-R6)
	exitConflict           = exitRefused // jobs migrate-legacy: a different migration or owner exists
	exitHostActive         = exitNotNow  // jobs migrate-legacy: a runtime job host holds the root
	exitUnclassified       = exitNotNow  // an error that names no code of its own
)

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

// exitError carries the code a failed command exits with.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// exitStatus is a failed command's process exit status: an exitError's own
// code, otherwise the table's not now.
func exitStatus(err error) int {
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.code
	}
	return exitUnclassified
}

// failedOtherwise gives an error that names no code the table's failed, for
// a command whose remaining failures the table calls failed (start).
func failedOtherwise(err error) error {
	var exit *exitError
	if err == nil || errors.Is(err, flag.ErrHelp) || errors.As(err, &exit) {
		return err
	}
	return &exitError{exitFailed, err}
}
