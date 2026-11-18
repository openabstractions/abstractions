//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	clicommand "github.com/openabstractions/abstractions/serve/command"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
)

// Setup's early stop (bundle.wxs BeginCoreUpgrade) closes the Panel, its
// background presenter and the runtime before Windows Installer replaces
// their files, under the upgrade exclusion. A copy started after that stop,
// from Start, a sign-in entry or a notification click, held its own program
// file again, and Windows listed it in the files-in-use question the early
// stop exists to avoid. The runtime already refuses to start then; the Panel
// and the presenter now do the same: while the installation's own CLI answers
// `service upgrade-check` with status 1 (the CLI table's not now) and a record
// naming the upgrade exclusion, they exit 3 before opening anything. A missing
// CLI, a development build and any other answer start normally.

const upgradeInProgressExit = 3

// upgradeCheckNotNow and upgradeCheckRecord are the CLI's answer while an
// installer holds the upgrade exclusion (serve/CONTRACT.md RUN-U1).
const (
	upgradeCheckNotNow = 1
	upgradeCheckRecord = "an upgrade of this installation is in progress"
)

// upgradeCheckStartBudget is how long a starting Panel or presenter waits on
// the CLI's answer before it starts normally.
const upgradeCheckStartBudget = 5 * time.Second

func exitDuringUpgrade() {
	ctx, cancel := context.WithTimeout(context.Background(), upgradeCheckStartBudget)
	defer cancel()
	if upgradeReplacingThisInstallation(ctx, os.Executable, runUpgradeCheck) {
		fmt.Fprintln(os.Stderr, "OpenAbstractions is being updated; open it again when the update finishes")
		os.Exit(upgradeInProgressExit)
	}
}

// upgradeReplacingThisInstallation asks the installation's CLI within the
// caller's deadline.
func upgradeReplacingThisInstallation(ctx context.Context, executable func() (string, error), check func(ctx context.Context, cli string) (int, string, error)) bool {
	self, err := executable()
	if err != nil {
		return false
	}
	cli := filepath.Join(filepath.Dir(self), "openabstractions.exe")
	if info, err := os.Stat(cli); err != nil || !info.Mode().IsRegular() {
		return false
	}
	code, record, err := check(ctx, cli)
	return err == nil && code == upgradeCheckNotNow && strings.Contains(record, upgradeCheckRecord)
}

// runUpgradeCheck returns the CLI's exit status and the start of its
// diagnostics.
func runUpgradeCheck(ctx context.Context, cli string) (int, string, error) {
	cmd := childproc.Hidden(exec.CommandContext(ctx, cli, clicommand.Service, clicommand.UpgradeCheck))
	var record boundedRecord
	cmd.Stderr = &record
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), record.String(), nil
	}
	if err != nil {
		return 0, "", err
	}
	return 0, record.String(), nil
}

// boundedRecord keeps the first 4 KiB written to it.
type boundedRecord struct{ b []byte }

func (r *boundedRecord) Write(p []byte) (int, error) {
	if room := 4096 - len(r.b); room > 0 {
		r.b = append(r.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (r *boundedRecord) String() string { return string(r.b) }
