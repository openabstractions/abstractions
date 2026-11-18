// Package command names the OA command-line tool's commands that other OA
// programs run.
package command

// Service is the command group that controls the runtime's service, and
// UpgradeCheck its subcommand that exits 1 while an upgrade of this
// installation is in progress.
const (
	Service      = "service"
	UpgradeCheck = "upgrade-check"
)
