package main

import (
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"
	"text/tabwriter"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

const applicationsUsage = `Usage: openabstractions applications <command>

Commands:
  list                 permission-filtered registered applications and current instances
  activate <name>      request one separately authorized bounded activation
  remove <name>        delete one registered application and its live instances
  install <folder>     place an app's OpenAbstractions package in your own folder
  uninstall <helper>   remove an installed app package; its permissions stay
  commands <name>      the commands a live instance serves that its manifest declares
  call <name> <command> [<json>]
                       call one command of a live instance with your own rights

list omits executable paths, start guidance and activation recipes. An instance
lists application-claimed interfaces and contexts; these grant no invocation
authority. activate returns ready only after a descriptor-program-and-session-
bound presence claims the registered readiness interface. It never focuses,
opens a document, terminates or restarts an application. remove needs the
application.manage permission on account; it deletes the registered descriptor
and its instances and leaves a running application process alone.

commands and call go through applications@3 with your own rights. A served
command the kept manifest does not declare is not listed and cannot be called.
--instance names a live instance; without it the application's only live
instance is used, and several instances refuse, listing them. call takes the
arguments as one JSON object, or --args-file FILE, and these options:
  --context NAME             a context of the instance (default: its current one)
  --propose                  ask for a proposal instead of applying
  --expected-revision REV    the revision the call applies to (default: current)
  --idempotency-key KEY      reuse it to retry the same call; the gateway
                             makes one when it is empty and prints it
  --proposal ID              apply this earlier proposal; arguments are {}
Omitted values take the gateway's defaults.

Every command accepts --endpoint, --timeout and --json. The endpoint is --endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the installed runtime.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.

Exit codes: 0 done (listed, ready, removed, applied, proposed or accepted),
1 not now (runtime not resolved, transport failure, unavailable or no live
instance), 2 misuse, 3 refused (disabled, forbidden, invalid, not_found,
launch_refused, identity_refused, or the application refused the call),
4 unknown, 5 failed (the accepted command failed), 6 still waiting (not
ready).
`

type applicationInterfaceOutput struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Contract string `json:"contract,omitempty"`
}

type applicationContextOutput struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Revision string `json:"revision"`
}

type applicationInstanceOutput struct {
	Instance      string                       `json:"instance"`
	Interfaces    []applicationInterfaceOutput `json:"interfaces"`
	Contexts      []applicationContextOutput   `json:"contexts"`
	ExpiresUnixMs int64                        `json:"expires_unix_ms"`
}

type applicationOutput struct {
	Name      string                      `json:"name"`
	Title     string                      `json:"title"`
	Scope     string                      `json:"scope"`
	Instances []applicationInstanceOutput `json:"instances"`
}

type applicationListOutput struct {
	Outcome      string              `json:"outcome"`
	Cursor       string              `json:"cursor"`
	Applications []applicationOutput `json:"applications"`
}

type applicationActivationOutput struct {
	Outcome     string `json:"outcome"`
	Application string `json:"application"`
	Instance    string `json:"instance,omitempty"`
	Started     bool   `json:"started"`
	Reason      string `json:"reason,omitempty"`
}

type applicationRemovalOutput struct {
	Outcome     string `json:"outcome"`
	Application string `json:"application"`
	Reason      string `json:"reason,omitempty"`
}

func applicationsCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, applicationsUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "applications: a command is required", "openabstractions applications --help")
	}
	command := "applications " + args[0]
	switch args[0] {
	case "list", "activate", "remove":
	case "install", "uninstall":
		return applicationsPackageCommand(args, output, diagnostics)
	case "commands", "call":
		return applicationsV3Command(args, output, diagnostics)
	default:
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("applications: no command called %q", args[0]), "openabstractions applications --help")
	}
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, applicationsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, applicationsUsage, args[1:], err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, applicationsUsage, "--timeout must not be negative")
	}
	if command == "applications list" && len(positional) != 0 {
		return flagMistake(diagnostics, command, applicationsUsage, "takes no arguments")
	}
	// The name's own format is not checked here: an unregistered or
	// mis-typed name is the server's own "unknown" outcome (exit 4), not a
	// usage mistake this command decides client-side.
	if (command == "applications activate" || command == "applications remove") && len(positional) != 1 {
		return flagMistake(diagnostics, command, applicationsUsage, "name exactly one application ID")
	}

	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, applicationsUsage)
	if err != nil {
		return err
	}
	call, done := w.call()
	applications, err := machine.ResolveApplicationsV2(call, client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	transport := func(err error) error {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}

	if command == "applications list" {
		call, done = w.call()
		page, err := applications.WithContext(call).Observe("", 0)
		done()
		if err != nil {
			return transport(err)
		}
		if page.Outcome != wire.ApplicationOutcomePage && page.Outcome != wire.ApplicationOutcomeStale {
			return refusal(command, page.Outcome.String(), "")
		}
		projected := projectApplications(page)
		if options.asJSON {
			return writeJSON(output, projected)
		}
		return printApplications(output, projected)
	}

	name := positional[0]
	if command == "applications remove" {
		call, done = w.call()
		change, err := applications.WithContext(call).Remove(name)
		done()
		if err != nil {
			return transport(err)
		}
		projected := applicationRemovalOutput{Outcome: change.Outcome.String(), Application: name, Reason: change.Reason}
		if options.asJSON {
			if err := writeJSON(output, projected); err != nil {
				return err
			}
		}
		if change.Outcome != wire.ApplicationOutcomeApplied {
			return refusal(command, change.Outcome.String(), change.Reason)
		}
		if options.asJSON {
			return nil
		}
		_, err = fmt.Fprintf(output, "removed %s\n", name)
		return err
	}
	call, done = w.call()
	result, err := applications.WithContext(call).Activate(name)
	done()
	if err != nil {
		return transport(err)
	}
	projected := applicationActivationOutput{Outcome: result.Outcome.String(), Application: name, Instance: result.Instance, Started: result.Started, Reason: result.Reason}
	if options.asJSON {
		if err := writeJSON(output, projected); err != nil {
			return err
		}
	}
	if result.Outcome != wire.ApplicationActivationOutcomeReady {
		return refusal(command, result.Outcome.String(), result.Reason)
	}
	if options.asJSON {
		return nil
	}
	verb := "reused"
	if result.Started {
		verb = "started"
	}
	_, err = fmt.Fprintf(output, "%s %s; instance %s\n", verb, name, result.Instance)
	return err
}

func projectApplications(page wire.ApplicationPage) applicationListOutput {
	out := applicationListOutput{Outcome: page.Outcome.String(), Cursor: page.Cursor, Applications: []applicationOutput{}}
	all := make([]wire.ApplicationDescriptor, 0, len(page.Applications))
	for _, entry := range page.Applications {
		all = append(all, entry.Descriptor)
	}
	var publishers appservice.PublisherCache
	for _, entry := range page.Applications {
		title := entry.Descriptor.Title
		if strings.TrimSpace(title) != "" {
			title = appservice.DisplayTitle(entry.Descriptor, integrations.TitleFactsOf(entry.Descriptor, all, publishers.Refresh))
		}
		app := applicationOutput{Name: entry.Descriptor.Name, Title: title, Scope: entry.Scope.String(), Instances: []applicationInstanceOutput{}}
		for _, instance := range entry.Instances {
			item := applicationInstanceOutput{Instance: instance.Instance, Interfaces: []applicationInterfaceOutput{}, Contexts: []applicationContextOutput{}, ExpiresUnixMs: instance.ExpiresUnixMs}
			for _, iface := range instance.Interfaces {
				item.Interfaces = append(item.Interfaces, applicationInterfaceOutput{Name: iface.Name, Protocol: iface.Protocol, Contract: iface.Contract})
			}
			for _, context := range instance.Contexts {
				item.Contexts = append(item.Contexts, applicationContextOutput{Name: context.Name, Title: context.Title, Revision: context.Revision})
			}
			app.Instances = append(app.Instances, item)
		}
		out.Applications = append(out.Applications, app)
	}
	return out
}

func printApplications(output io.Writer, page applicationListOutput) error {
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "NAME\tTITLE\tSCOPE\tINSTANCES\tINTERFACES\tCONTEXTS")
	for _, app := range page.Applications {
		interfaces, contexts := []string{}, []string{}
		for _, instance := range app.Instances {
			for _, iface := range instance.Interfaces {
				interfaces = append(interfaces, iface.Name)
			}
			for _, context := range instance.Contexts {
				contexts = append(contexts, context.Title)
			}
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%d\t%s\t%s\n", app.Name, app.Title, app.Scope, len(app.Instances), strings.Join(interfaces, ","), strings.Join(contexts, ","))
	}
	return table.Flush()
}
