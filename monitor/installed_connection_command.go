package main

import (
	"fmt"
	"io"
	"regexp"
)

// installedConnectionCommand is a command an integration's plugin or an
// earlier integration installer gives the Panel, read by its form:
// --read-<name>-connection alone, --connect-<name> alone, and
// -prepare-<name>-integration with its receipt file. <name> is a catalogue
// entry with a helper on this platform.
type installedConnectionCommand struct {
	verb       string
	connection installedAgentConnection
	receipt    string
}

var installedConnectionForms = []struct {
	verb string
	form *regexp.Regexp
}{
	{"read", regexp.MustCompile(`^--?read-([a-z0-9][a-z0-9-]*)-connection$`)},
	{"connect", regexp.MustCompile(`^--?connect-([a-z0-9][a-z0-9-]*)$`)},
	{"prepare", regexp.MustCompile(`^--?prepare-([a-z0-9][a-z0-9-]*)-integration(?:=(.*))?$`)},
}

// parseInstalledConnectionCommand reports whether args start with one of the
// forms. A matched command with an unknown name, or with arguments its form
// does not take, is refused with err.
func parseInstalledConnectionCommand(args []string) (installedConnectionCommand, bool, error) {
	if len(args) == 0 {
		return installedConnectionCommand{}, false, nil
	}
	for _, f := range installedConnectionForms {
		m := f.form.FindStringSubmatch(args[0])
		if m == nil {
			continue
		}
		connection, known := installedConnectionNamed(m[1])
		if !known {
			return installedConnectionCommand{}, true, fmt.Errorf("%s names no integration OpenAbstractions knows", args[0])
		}
		cmd := installedConnectionCommand{verb: f.verb, connection: connection}
		switch {
		case f.verb != "prepare" && len(args) == 1:
		case f.verb == "prepare" && len(args) == 1 && len(m) > 2 && m[2] != "":
			cmd.receipt = m[2]
		case f.verb == "prepare" && len(args) == 2 && m[2] == "" && args[1] != "":
			cmd.receipt = args[1]
		default:
			return installedConnectionCommand{}, true, fmt.Errorf("%s must be used alone", args[0])
		}
		return cmd, true, nil
	}
	return installedConnectionCommand{}, false, nil
}

// runInstalledConnectionCommand runs a parsed command and returns the
// process exit status: 2 for a refused command.
func runInstalledConnectionCommand(cmd installedConnectionCommand, refused error, stderr io.Writer) int {
	if refused != nil {
		fmt.Fprintln(stderr, refused)
		return 2
	}
	switch cmd.verb {
	case "prepare":
		if preparationElevated() {
			fmt.Fprintln(stderr, "-prepare-integration runs as the installing person, never with administrator rights")
			return 2
		}
		if err := runInstalledIntegrationPreparation(cmd.connection.party, cmd.receipt); err != nil {
			fmt.Fprintln(stderr, err)
			return integrationPreparationExitCode(err)
		}
		return 0
	default:
		if err := runInstalledAgentConnection(cmd.connection, cmd.verb == "read"); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
}
