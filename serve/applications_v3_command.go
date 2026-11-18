package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// applicationsV3Contract is the gateway commands and call go through, with
// the caller's own rights (APPLICATIONS-CLIENT-V3, ruling 2026-11-24 item 28).
const applicationsV3Contract = "abstraction.facade/applications@3"

// applicationsV3Client binds applications@3 for one command. ctx bounds every
// call the client makes.
var applicationsV3Client = func(ctx context.Context, machine *client.Machine) (*applications.ApplicationsClient, error) {
	binding, err := machine.ResolveService(ctx, applicationsV3Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsClient(binding.Transport().WithDefaults(callBudget, 1<<20).WithContext(ctx)), nil
}

type applicationCommandOutput struct {
	Name        string          `json:"name"`
	Class       string          `json:"class"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	Proposable  bool            `json:"proposable"`
}

type applicationCommandsOutput struct {
	Outcome     string                     `json:"outcome"`
	Application string                     `json:"application"`
	Instance    string                     `json:"instance"`
	Commands    []applicationCommandOutput `json:"commands"`
	Reason      string                     `json:"reason,omitempty"`
}

type applicationCallOutput struct {
	Outcome     string          `json:"outcome"`
	Application string          `json:"application"`
	Instance    string          `json:"instance"`
	Command     string          `json:"command"`
	Reason      string          `json:"reason,omitempty"`
	Answer      json.RawMessage `json:"answer,omitempty"`
}

// applicationsV3Command runs `applications commands` and `applications call`.
func applicationsV3Command(args []string, output, diagnostics io.Writer) error {
	command := "applications " + args[0]
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, applicationsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	var instance, context, expected, key, proposal, argsFile string
	var propose bool
	flags.StringVar(&instance, "instance", "", "a live instance of the application")
	if args[0] == "call" {
		flags.StringVar(&context, "context", "", "a context of the instance")
		flags.BoolVar(&propose, "propose", false, "ask for a proposal")
		flags.StringVar(&expected, "expected-revision", "", "the revision the call applies to")
		flags.StringVar(&key, "idempotency-key", "", "the call's idempotency key")
		flags.StringVar(&proposal, "proposal", "", "an earlier proposal to apply")
		flags.StringVar(&argsFile, "args-file", "", "a file holding the JSON arguments")
	}
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, applicationsUsage, args[1:], err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, applicationsUsage, "--timeout must not be negative")
	}
	var arguments string
	if args[0] == "commands" {
		if len(positional) != 1 {
			return flagMistake(diagnostics, command, applicationsUsage, "name exactly one application ID")
		}
	} else {
		if len(positional) < 2 || len(positional) > 3 {
			return flagMistake(diagnostics, command, applicationsUsage, "name one application ID, one command and at most one JSON argument")
		}
		if len(positional) == 3 && argsFile != "" {
			return flagMistake(diagnostics, command, applicationsUsage, "give the arguments inline or with --args-file, not both")
		}
		arguments = "{}"
		if len(positional) == 3 {
			arguments = positional[2]
		}
		if argsFile != "" {
			data, err := os.ReadFile(argsFile)
			if err != nil {
				return flagMistake(diagnostics, command, applicationsUsage, pathProblem("--args-file", argsFile, err))
			}
			arguments = string(data)
		}
		var object map[string]json.RawMessage
		if json.Unmarshal([]byte(arguments), &object) != nil || object == nil {
			return flagMistake(diagnostics, command, applicationsUsage, "the arguments must be one JSON object")
		}
	}

	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, applicationsUsage)
	if err != nil {
		return err
	}
	gateway, err := applicationsV3Client(w.ctx, machine)
	if err != nil {
		return notResolved(command, source, err)
	}
	name := positional[0]
	if instance == "" {
		if instance, err = onlyLiveInstance(command, gateway, name); err != nil {
			return err
		}
	}
	if args[0] == "commands" {
		return applicationsCommands(command, gateway, name, instance, output, options.asJSON)
	}
	call := appmodel.GatewayCall{Application: name, Instance: instance, Tool: positional[1], Arguments: arguments,
		ExpectedRevision: expected, IdempotencyKey: key, Context: context, Proposal: proposal}
	if propose {
		mode := appmodel.InvokeModePropose
		call.Mode = &mode
	}
	return applicationsCall(command, gateway, call, output, options.asJSON)
}

// v3Transport is a transport failure of an applications@3 call.
func v3Transport(command string, err error) error {
	return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
}

// onlyLiveInstance reads the application through Describe, with the
// caller's own rights, and returns its one live instance.
func onlyLiveInstance(command string, gateway *applications.ApplicationsClient, name string) (string, error) {
	described, err := gateway.Describe(appmodel.ApplicationsQuery{Application: name})
	if err != nil {
		return "", v3Transport(command, err)
	}
	if described.Outcome != applications.OutcomePage {
		return "", refusal(command, described.Outcome.String(), described.Reason)
	}
	listing := described.Answer
	if listing == nil {
		return "", refusal(command, "unknown", "describe answered no listing")
	}
	if listing.Outcome != appmodel.ReadingOutcomePage {
		return "", refusal(command, listing.Outcome.String(), listing.Reason)
	}
	live := []string{}
	for _, app := range listing.Applications {
		if app.Application != name {
			continue
		}
		for _, instance := range app.Instances {
			if instance.Reason == "" {
				live = append(live, instance.Instance)
			}
		}
	}
	switch len(live) {
	case 0:
		return "", &oasetup.ExitError{Code: oasetup.ExitUnavailable, Err: fmt.Errorf("%s: %s has no live instance; start it, or name one with --instance", command, name)}
	case 1:
		return live[0], nil
	}
	return "", &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s has %d live instances; name one with --instance: %s", command, name, len(live), strings.Join(live, ", "))}
}

func applicationsCommands(command string, gateway *applications.ApplicationsClient, name, instance string, output io.Writer, asJSON bool) error {
	listed, err := gateway.Commands(appmodel.CommandsQuery{Application: name, Instance: instance})
	if err != nil {
		return v3Transport(command, err)
	}
	projected := applicationCommandsOutput{Outcome: listed.Outcome.String(), Application: name, Instance: instance, Commands: []applicationCommandOutput{}, Reason: listed.Reason}
	outcome, reason := listed.Outcome.String(), listed.Reason
	if listed.Outcome == applications.OutcomePage && listed.Answer != nil {
		outcome, reason = listed.Answer.Outcome.String(), listed.Answer.Reason
		projected.Outcome, projected.Reason = outcome, reason
		for _, spec := range listed.Answer.Commands {
			projected.Commands = append(projected.Commands, applicationCommandOutput{Name: spec.Name, Class: spec.Class.String(), Title: spec.Title,
				Description: spec.Description, InputSchema: json.RawMessage(compactJSON(spec.InputSchema)), Proposable: spec.Proposable})
		}
	}
	if asJSON {
		if err := writeJSON(output, projected); err != nil {
			return err
		}
	}
	if outcome != "page" {
		return refusal(command, outcome, reason)
	}
	if asJSON {
		return nil
	}
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "COMMAND\tCLASS\tTITLE\tARGUMENTS")
	for _, c := range projected.Commands {
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", c.Name, c.Class, c.Title, c.InputSchema)
	}
	return table.Flush()
}

func applicationsCall(command string, gateway *applications.ApplicationsClient, call appmodel.GatewayCall, output io.Writer, asJSON bool) error {
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return err
	}
	out, err := gateway.Call(key, call)
	if err != nil {
		return v3Transport(command, err)
	}
	projected := applicationCallOutput{Outcome: out.Outcome.String(), Application: call.Application, Instance: call.Instance, Command: call.Tool, Reason: out.Reason}
	if out.Answer != nil {
		raw, err := appmodel.ToJSON(out.Answer)
		if err != nil {
			return err
		}
		projected.Answer = json.RawMessage(compactJSON(string(raw)))
	}
	result := (*appmodel.CommandResult)(nil)
	if out.Outcome == applications.OutcomeApplied && out.Answer != nil {
		result = out.Answer.Result
	}
	if result != nil {
		projected.Outcome, projected.Reason = result.Outcome.String(), result.Reason
	}
	if asJSON {
		if err := writeJSON(output, projected); err != nil {
			return err
		}
	}
	if out.Outcome != applications.OutcomeApplied {
		return refusal(command, out.Outcome.String(), out.Reason)
	}
	if result == nil {
		// A binding tool answers its own record.
		if asJSON {
			return nil
		}
		_, err := fmt.Fprintf(output, "%s\n", projected.Answer)
		return err
	}
	switch result.Outcome {
	case appmodel.CommandOutcomeApplied, appmodel.CommandOutcomeProposed, appmodel.CommandOutcomeAccepted:
	case appmodel.CommandOutcomeFailed:
		return &oasetup.ExitError{Code: oasetup.ExitEnded, Err: fmt.Errorf("%s: failed: %s", command, result.Reason)}
	case appmodel.CommandOutcomeExhausted:
		return refusal(command, "unavailable", "exhausted "+result.Reason)
	default:
		return refusal(command, result.Outcome.String(), result.Reason)
	}
	if asJSON {
		return nil
	}
	return printCommandResult(output, call, result)
}

func printCommandResult(output io.Writer, call appmodel.GatewayCall, result *appmodel.CommandResult) error {
	var line string
	switch result.Outcome {
	case appmodel.CommandOutcomeProposed:
		line = fmt.Sprintf("proposed %s: %s; proposal %s at revision %s", call.Tool, result.Summary, result.Proposal, result.Revision)
	case appmodel.CommandOutcomeAccepted:
		line = fmt.Sprintf("accepted %s; job %s", call.Tool, result.Job)
	default:
		line = fmt.Sprintf("applied %s; revision %s", call.Tool, result.Revision)
		if effects := compactJSON(result.Effects); effects != "" && effects != "{}" {
			line += "; effects " + effects
		}
	}
	if result.IdempotencyKey != "" {
		line += "; key " + result.IdempotencyKey
	}
	_, err := fmt.Fprintln(output, line)
	return err
}

// compactJSON is raw JSON without insignificant whitespace, or raw itself
// when it does not parse.
func compactJSON(raw string) string {
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(raw)); err != nil {
		return strings.TrimSpace(raw)
	}
	return out.String()
}
