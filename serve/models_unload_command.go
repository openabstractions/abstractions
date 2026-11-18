package main

import (
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/client"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// modelsUnloadCommand frees the memory one loaded model holds through
// residents@1 Unload: the host waits for running calls, saves each
// conversation and stops the model. Without --host it names the one host the
// router's last survey lists the model as loaded on.
func modelsUnloadCommand(command string, args []string, output, diagnostics io.Writer) error {
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	host := flags.String("host", "", "the host that holds the model")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, modelsUsage, args, err)
	}
	if len(positional) != 1 || strings.TrimSpace(positional[0]) == "" {
		return flagMistake(diagnostics, command, modelsUsage, "name exactly one loaded model")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, modelsUsage, "--timeout must not be negative")
	}
	model := positional[0]
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, modelsUsage)
	if err != nil {
		return err
	}
	endpoint, _ := resolveEndpoint(options.endpoint)
	if *host == "" {
		call, done := w.call()
		routes, err := machine.ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
		done()
		if err != nil {
			return notResolvedEndpoint(command, endpoint, options.runtimeProgram, source, err)
		}
		call, done = w.call()
		snapshot, err := routes.WithContext(call).Hosts(false)
		done()
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		var holders []string
		for _, row := range projectResidents(snapshot.Hosts) {
			if row.Model == model {
				holders = append(holders, row.Host)
			}
		}
		switch len(holders) {
		case 0:
			return refusal(command, string(routerwire.ResidentOutcomeNotLoaded), "no host lists "+model+" as loaded")
		case 1:
			*host = holders[0]
		default:
			return flagMistake(diagnostics, command, modelsUsage, "--host names one of "+strings.Join(holders, ", "))
		}
	}
	call, done := w.call()
	defer done()
	binding, err := machine.ResolveService(call, client.RouterResidentsContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return notResolvedEndpoint(command, endpoint, options.runtimeProgram, source, err)
	}
	change, err := routerwire.NewResidentsClient(binding.Transport().WithContext(call)).Unload(*host, model)
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if options.asJSON {
		if err := writeJSON(output, change); err != nil {
			return err
		}
	}
	switch change.Outcome {
	case routerwire.ResidentOutcomeUnloaded, routerwire.ResidentOutcomeUnloading:
		if options.asJSON {
			return nil
		}
		_, err := fmt.Fprintf(output, "%s on %s: %s, %s freed\n", change.Model, change.Host, change.Outcome, gigabytes(change.Freed))
		return err
	}
	return refusal(command, string(change.Outcome), change.Reason)
}
