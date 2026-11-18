package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"path/filepath"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

const activityUsage = `Usage: openabstractions activity --app PROGRAM --json [options]

Reads the complete retained Activity of one emitter, named by its absolute
program path. The logging service checks this caller's existing rights.
Each page line names the cursor, continuation and number of following Record
lines. The final end line confirms the stream reached its end. A refusal or
incomplete stream exits nonzero without an end line.

  --timeout DURATION     bound the whole read (default 90s)
  --endpoint ENDPOINT    name a runtime endpoint explicitly
  --runtime-program PATH verify the runtime program under this account

The command discovers the installed runtime by default. A named endpoint from
--endpoint or ABSTRACTION_RUNTIME_ENDPOINT requires --runtime-program.
`

type activityPage struct {
	Kind    string `json:"kind"`
	Cursor  string `json:"cursor"`
	Next    string `json:"next"`
	Records int    `json:"records"`
}

func activityCommand(args []string, output, diagnostics io.Writer) error {
	const command = "activity"
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, activityUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	app := flags.String("app", "", "absolute program path of the emitter")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, activityUsage, args, err)
	}
	program := identity.NormalizeSubjectProgram(*app)
	if len(positional) != 0 || !options.asJSON || !filepath.IsAbs(*app) || !identity.ValidSubjectProgram(program) {
		return flagMistake(diagnostics, command, activityUsage, "give --app with an absolute program path and --json")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, activityUsage, "--timeout must not be negative")
	}
	if options.budget == 0 {
		options.budget = 90 * time.Second
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, _, err := activityRuntime(w.ctx, options, diagnostics, command, activityUsage)
	if err != nil {
		return err
	}
	read, err := activityRead(w, machine, source, command, program)
	if err != nil {
		return err
	}
	return writeActivity(output, read)
}

// activityRuntime pins the selection without activating an absent runtime.
func activityRuntime(ctx context.Context, options serviceOptions, diagnostics io.Writer, command, usage string) (*client.Machine, endpointSource, string, error) {
	_, source := resolveEndpoint(options.endpoint)
	if source == endpointInstalled && options.runtimeProgram == "" {
		selected, err := bootstrap.SelectInstalled(ctx)
		if err != nil {
			return nil, source, "", notResolved(command, source, err)
		}
		return client.NewVerified(selected.Endpoint, selected.Server), source, selected.Server.Program, nil
	}
	machine, source, err := options.verifiedMachine(diagnostics, command, usage)
	return machine, source, options.runtimeProgram, err
}

type activityReadPage func(string) (wire.CompleteLogPage, error)

func activityRead(w *waiting, machine *client.Machine, source endpointSource, command, program string) (activityReadPage, error) {
	call, done := w.call()
	reader, err := machine.ResolveLoggingReaderV2(call, client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return nil, notResolved(command, source, err)
	}
	target := wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionOneApp, Program: program}
	return func(cursor string) (wire.CompleteLogPage, error) {
		call, done := w.call()
		defer done()
		return reader.WithContext(call).ReadComplete(target, cursor, 256, 65536)
	}, nil
}

func writeActivity(output io.Writer, read activityReadPage) error {
	end, err := scanActivity("activity", read, func(cursor string, page wire.CompleteLogPage) error {
		if err := writeJSON(output, activityPage{Kind: "page", Cursor: cursor, Next: page.Next, Records: len(page.Records)}); err != nil {
			return err
		}
		for i := range page.Records {
			if err := writeLogRecordJSON(output, &page.Records[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(output, struct {
		Kind   string `json:"kind"`
		Cursor string `json:"cursor"`
	}{Kind: "end", Cursor: end})
}

func scanActivity(command string, read activityReadPage, accept func(string, wire.CompleteLogPage) error) (string, error) {
	cursor := ""
	seen := map[string]bool{cursor: true}
	for {
		page, err := read(cursor)
		if err != nil {
			return "", &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		switch page.Outcome {
		case wire.CompleteLogOutcomePage:
		case wire.CompleteLogOutcomeForbidden, wire.CompleteLogOutcomeNotPermitted:
			return "", &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s", command, page.Outcome)}
		default:
			return "", &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: incomplete retained Activity (%s)", command, page.Outcome)}
		}
		if page.Next == "" || seen[page.Next] && (!page.AtEnd || page.Next != cursor || len(page.Records) != 0) {
			return "", &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: invalid retained Activity continuation", command)}
		}
		if err := accept(cursor, page); err != nil {
			return "", err
		}
		if page.AtEnd {
			return page.Next, nil
		}
		cursor = page.Next
		seen[cursor] = true
	}
}
