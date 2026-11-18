package main

import (
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/userpackage"
)

const applicationsPackageUsage = `Usage: openabstractions applications install <folder>
       openabstractions applications uninstall <helper>

install places an app's OpenAbstractions package into your own integrations
folder: <folder> holds the helper and its signed documents, and the package's
VERSION file lies three folders above it, as in the package tarball. An update
replaces the installed version in one step and keeps its permissions; an older
version is refused. uninstall removes the helper's folder; the app's
permissions stay.

Exit codes: 0 done, 2 misuse, 3 refused.
`

// applicationsPackageCommand runs applications install and uninstall, which
// change this account's own integrations folder and need no runtime.
func applicationsPackageCommand(args []string, output, diagnostics io.Writer) error {
	command := "applications " + args[0]
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, applicationsPackageUsage)
		return err
	}
	if len(args) != 2 || strings.HasPrefix(args[1], "-") {
		return flagMistake(diagnostics, command, applicationsPackageUsage, "name exactly one folder or helper")
	}
	if args[0] == "uninstall" {
		if err := userpackage.Uninstall(args[1]); err != nil {
			fmt.Fprintln(diagnostics, err)
			return &oasetup.ExitError{Code: oasetup.ExitRefused, Err: err}
		}
		fmt.Fprintf(output, "removed %s\n", args[1])
		return nil
	}
	folder, err := filepath.Abs(args[1])
	if err != nil {
		return flagMistake(diagnostics, command, applicationsPackageUsage, err.Error())
	}
	raw, err := os.ReadFile(filepath.Join(folder, "..", "..", "..", "VERSION"))
	if err != nil {
		fmt.Fprintf(diagnostics, "applications install: the package's VERSION file is unreadable: %v\n", err)
		return &oasetup.ExitError{Code: oasetup.ExitRefused, Err: err}
	}
	installed, err := userpackage.Install(folder, strings.TrimSpace(string(raw)), "")
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return &oasetup.ExitError{Code: oasetup.ExitRefused, Err: err}
	}
	fmt.Fprintf(output, "installed %s\n", installed)
	return nil
}
