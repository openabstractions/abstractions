package main

import (
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

const boxAppUsage = `Usage: openabstractions box app <app> [on|off] [--endpoint E] [--runtime-program PATH] [--timeout D] [--json]

Show or set whether OpenAbstractions starts <app> in its box. on starts it
in its box from its next start, off outside one. With neither, show the
state and who set it: you, or the app's own declaration. An app OA ships
with a box declared starts in its box until you turn
it off. Any other app starts outside a box until you turn it on. A running
app keeps how it started.

Only you set this, from this command in your own terminal or from the
app's page in the Panel. Another app, an agent and a box are refused.

Exit codes: 0 done (shown or set), 1 not now (runtime not resolved,
transport failure or unavailable), 2 misuse, 3 refused.
`

// boxAppCommand is `openabstractions box app`: the person's own command
// through the runtime's person door, abstraction.applications/operator@1
// ReadBox and SetBox.
func boxAppCommand(args []string, output, diagnostics io.Writer) error {
	const command = "box app"
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, boxAppUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, boxAppUsage, args, err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, boxAppUsage, "--timeout must not be negative")
	}
	if len(positional) < 1 || len(positional) > 2 {
		return flagMistake(diagnostics, command, boxAppUsage, "name one application, then on or off")
	}
	app := positional[0]
	if !identity.ValidBoxApp(app) {
		return flagMistake(diagnostics, command, boxAppUsage, fmt.Sprintf("%q is not an application name: lower-case letters, digits and hyphens", app))
	}
	set, boxed := len(positional) == 2, false
	if set {
		switch positional[1] {
		case "on":
			boxed = true
		case "off":
		default:
			return flagMistake(diagnostics, command, boxAppUsage, fmt.Sprintf("%q is neither on nor off", positional[1]))
		}
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, boxAppUsage)
	if err != nil {
		return err
	}
	call, done := w.call()
	binding, err := machine.ResolveService(call, "abstraction.facade/applications@3", client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	call, done = w.call()
	operator := applications.NewApplicationsOperatorClient(binding.Transport().WithContext(call))
	var state applications.ApplicationBox
	if set {
		state, err = operator.SetBox(app, boxed)
	} else {
		state, err = operator.ReadBox(app)
	}
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if options.asJSON {
		if err := writeBoxAppJSON(output, app, state); err != nil {
			return err
		}
	}
	if state.Outcome != applications.OutcomeApplied && state.Outcome != applications.OutcomePage {
		return refusal(command, state.Outcome.String(), state.Reason)
	}
	if options.asJSON {
		return nil
	}
	_, err = io.WriteString(output, boxAppSentence(app, state, set))
	return err
}

// writeBoxAppJSON prints the app's state as the generated ApplicationBox
// codec writes it, one line, naming the app asked about. A refusal carries
// an empty application on the wire; the line still names the app.
func writeBoxAppJSON(output io.Writer, app string, state applications.ApplicationBox) error {
	state.Application = app
	raw, err := applications.ToJSON(&state)
	if err != nil {
		return err
	}
	_, err = io.WriteString(output, compactJSON(string(raw))+"\n")
	return err
}

// boxAppSentence is the line the person reads for one app's state.
func boxAppSentence(app string, state applications.ApplicationBox, set bool) string {
	where := "outside a box"
	if state.Boxed {
		where = "in its box"
	}
	if set {
		return fmt.Sprintf("%s starts %s from its next start.\n", app, where)
	}
	switch state.Source {
	case applications.BoxSourcePerson:
		return fmt.Sprintf("%s starts %s. You set this.\n", app, where)
	case applications.BoxSourceDeclaration:
		return fmt.Sprintf("%s starts %s, as the app declares.\n", app, where)
	}
	return fmt.Sprintf("%s starts %s.\n", app, where)
}
