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

const setupUsage = `Usage: openabstractions setup steps --json [options]

Reads the installed native Panel's retained Setup step receipts through OA
logging under the caller's existing rights. A step that has been accepted
and has no terminal result reads as running.

  --timeout DURATION     bound the whole read (default 90s)
  --endpoint ENDPOINT    name a runtime endpoint explicitly
  --runtime-program PATH verify the runtime program under this account

The command discovers the installed runtime by default. A named endpoint from
--endpoint or ABSTRACTION_RUNTIME_ENDPOINT requires --runtime-program.
`

func setupCommand(args []string, output, diagnostics io.Writer) error {
	const command = "setup steps"
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, setupUsage)
		return err
	}
	if len(args) == 0 || args[0] != "steps" {
		return oasetup.CommandMistake(diagnostics, "setup: give the steps command", "openabstractions setup --help")
	}
	args = args[1:]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, setupUsage, args, err)
	}
	if len(positional) != 0 || !options.asJSON {
		return flagMistake(diagnostics, command, setupUsage, "give --json without positional arguments")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, setupUsage, "--timeout must not be negative")
	}
	if options.budget == 0 {
		options.budget = 90 * time.Second
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, panel, err := setupRuntime(w.ctx, options, diagnostics, bootstrap.SelectInstalled)
	if err != nil {
		return err
	}
	read, err := activityRead(w, machine, source, command, panel)
	if err != nil {
		return err
	}
	return writeSetupSteps(output, read)
}

// Setup receipts belong to the registered Panel sibling. A caller-supplied
// runtime file alias can authenticate the image, but it cannot name that Panel.
func setupRuntime(ctx context.Context, options serviceOptions, diagnostics io.Writer,
	selectInstalled func(context.Context) (bootstrap.Selection, error)) (*client.Machine, endpointSource, string, error) {
	const command = "setup steps"
	endpoint, source := resolveEndpoint(options.endpoint)
	if (source == endpointInstalled) != (options.runtimeProgram == "") {
		return nil, source, "", flagMistake(diagnostics, command, setupUsage, "a named endpoint and its --runtime-program are required together")
	}
	selected, err := selectInstalled(ctx)
	if err != nil {
		return nil, source, "", notResolved(command, source, err)
	}
	program := selected.Server.Program
	if source != endpointInstalled {
		if !filepath.IsAbs(options.runtimeProgram) ||
			!identity.SamePathName(identity.CanonicalProgramPath(options.runtimeProgram), program) {
			return nil, source, "", flagMistake(diagnostics, command, setupUsage, "--runtime-program must name the registered installation")
		}
		selected.Endpoint = endpoint
	}
	panel := identity.NormalizeSubjectProgram(filepath.Join(filepath.Dir(program), oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0]))
	return client.NewVerified(selected.Endpoint, selected.Server), source, panel, nil
}

type setupStepReceipt struct {
	StepID     string `json:"step_id"`
	Action     string `json:"action"`
	Component  string `json:"component"`
	Outcome    string `json:"outcome"`
	AcceptedAt string `json:"accepted_at"`
	EndedAt    string `json:"ended_at,omitempty"`
}

func writeSetupSteps(output io.Writer, read activityReadPage) error {
	steps := []setupStepReceipt{}
	byID := map[string]int{}
	_, err := scanActivity("setup steps", read, func(_ string, page wire.CompleteLogPage) error {
		for _, record := range page.Records {
			if record.Level != wire.LevelInfo {
				continue
			}
			id := record.Attrs["setup_step"]
			index, found := byID[id]
			switch record.Msg {
			case "setup step accepted":
				action, component := record.Attrs["action"], record.Attrs["component"]
				if id == "" || action == "" || component == "" || found {
					return fmt.Errorf("setup steps: invalid acceptance for step %q", id)
				}
				byID[id] = len(steps)
				steps = append(steps, setupStepReceipt{
					StepID: id, Action: action, Component: component, Outcome: "running", AcceptedAt: record.Time,
				})
			case "setup step ended":
				outcome := record.Attrs["outcome"]
				if !found || steps[index].Outcome != "running" ||
					(outcome != "succeeded" && outcome != "failed" && outcome != "cancelled") {
					return fmt.Errorf("setup steps: invalid terminal result for step %q", id)
				}
				steps[index].Outcome, steps[index].EndedAt = outcome, record.Time
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(output, steps)
}
