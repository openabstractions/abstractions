package oasetup

// The exit-code table of the openabstractions binary (RUN-E2, ruling 24 of
// RULINGS-2026-11-24-backlog-batch). Its numbers are DL-E9's, extended with
// failed and still waiting. Every command exits with one of these codes and
// gives it this meaning; each help page's "Exit codes:" paragraph names a
// code by its word here (TestEveryHelpExitCodeComesFromTheTable).
const (
	ExitDone        = 0   // done
	ExitNotNow      = 1   // not now: unavailable, try later
	ExitUsage       = 2   // misuse: fix the command line; nothing was attempted
	ExitRefused     = 3   // refused: change the request or stop
	ExitUnknown     = 4   // unknown: the outcome is uncertain; find out first
	ExitFailed      = 5   // failed: ended without the result
	ExitWaiting     = 6   // still waiting: the budget ran out or the result is not ready
	ExitStartAgain  = 7   // start again: run the same command again now; a fresh process takes up what this one could not
	ExitInterrupted = 130 // interrupted: 128 + SIGINT
)

// The names commands use, each one row of the table.
const (
	ExitNotResolved        = ExitNotNow  // no runtime resolved, a transport failure, an output error
	ExitUnavailable        = ExitNotNow  // the contract's unavailable: repeat the same command later
	ExitRefusedCall        = ExitRefused // forbidden, invalid, key_conflict, unsupported, an absent id
	ExitEnded              = ExitFailed  // the work ended failed or cancelled
	ExitUncertain          = ExitUnknown // the contract's unknown: acceptance or observation uncertain
	ExitUpgradeInProgress  = ExitNotNow  // an installer holds the upgrade exclusion (RUN-U1)
	ExitVirtualizedProfile = ExitRefused // a packaged app's private copy of AppData (RUN-R6)
	ExitConflict           = ExitRefused // jobs migrate-legacy: a different migration or owner exists
	ExitHostActive         = ExitNotNow  // jobs migrate-legacy: a runtime job host holds the root
	ExitUnclassified       = ExitNotNow  // an error that names no code of its own
)

// ExitError carries the code a failed command exits with.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

func (e *ExitError) Unwrap() error { return e.Err }
