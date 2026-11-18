package main

import (
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	lend "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend"
)

const modelsUsage = `Usage: openabstractions models <command>

Lends a model file one store on this machine already holds to an engine
installed here, so that engine serves it. A lend is a link: a symbolic one, a
hard one where the operating system or the volume refuses it, and a copy only
when --copy asks for one. The original is never moved, renamed or deleted.

The object is named the way the storage inventory names it — the store and the
id that inventory gives it — and never by path. Read the names with
"openabstractions probe" or the runtime's own inventory; the path belongs to
the provider that holds the store.

A hosted model is the other way round: the model host loads the file itself,
with the pinned llama.cpp release modelhostd staged, and serves it through the runtime
like any other provider. One copy is loaded and every application shares it.
Its residency is held under a lease of abstraction.resource/leases@1, so the
card can be asked back: a yield request stops the engine and releases the
lease, and so does the idle time passing with nothing asking.

Once the model host is declared with an engine, the runtime hosts every chat
GGUF the storage inventory finds in a model folder another app keeps on this
computer, or in Setup's folders, one per family, under its family name, and
stops hosting one whose file is gone. A model taken away with "models
unhost" stays away until "models host" names it, or its family, again. Unhosting the last model withdraws the model host; its removal holds
for a model host declared later as well.

Commands:
  models offers --profile chat --json
                       read all chat model offers for this caller
  models lend <store>/<id> --to ENGINE [--copy]
                       place that object in the engine's own directory
  models unlend <entry> take one lend back: the link and the directories the
                       lend created go, the source file stays
  models lends         the ledger: every lend in force, oldest first
  models host <store>/<id> [--as NAME] [--engine-id ID] [--engine-arg ARG] [--content DIGEST]
                       host that object in the installed engine package that
                       reads its format: the package serves it as a model of
                       its own, loaded once, under a lease
  models host --video-model SET (--video-engine PATH | --get [--credential NAME])
                       set the model host's sd-server video; with an object,
                       both in one command
  models unhost <store>/<id>
                       stop hosting it; the last one withdraws the model host
                       and stops its engine
  models hosts         every hosted model, and the engine they are loaded with
  models ps [--fresh]  the models loaded now: each one's host, card, size,
                       idle time and when it unloads if nothing uses it
  models pack <file or folder> <out>
                       use the standalone modelpack tool for pack, info, verify,
                       restore and measure ("modelpack --help")

models host:
  --engine-id ID       the engine of the installed package that hosts the
                       model, when several packages read its format
  --as NAME            the name callers ask for; the store's own name for the
                       content by default, so the router's family and the
                       inventory's held_in name the same model. A store name
                       that is a file digest gives way to the model's family
                       its descriptor states; a name that is still a digest
                       is refused
  --content DIGEST     retain the reviewed catalogue SHA-256 and object size
  --embeddings         start the engine with embeddings and publish
                       abstraction.inference/embed@1 beside chat@1
  --idle DURATION      unload a model nothing has asked for
  --engine-arg ARG     one engine word, passed to the package's engine;
                       repeatable. The words replace the ones given before;
                       the package's own words stay. The package refuses a
                       word its engine does not take
  --state DIR          the model host's state folder, where engine install
                       recorded the engine; passed to engine check and to the
                       declared provider. The provider's default otherwise
  --program PATH       the model host provider; beside this command by default
  --video-model SET    a video model the video package offers, by its model
                       name, that the provider serves for profile video
  --video-kind WORD    the provider's word for the engine the video runs on,
                       passed to it unread; the line's earlier word by default
  --video-engine PATH  the video engine the provider's engine install staged
  --get                download every file of the installed engine package's
                       --video-model offer through download jobs by SHA-256;
                       the package serves it
  --credential NAME    with --get: a registered Hugging Face credential for
                       a gated publisher's files
  --card N             the card the engines load into; 0 by default
                       Each engine is proven with "modelhostd engine check"
                       before declaring. Every setting is kept in one
                       declaration, replaced in place; a run that would
                       change nothing writes nothing
  --provider-endpoint NAME, --resource-endpoint PATH
                       the provider's own OA endpoint, and where
                       abstraction.resource/leases@1 answers when it is not
                       the runtime that starts the provider; by default the
                       declaration names none and that runtime tells the
                       provider its own (ABSTRACTION_RESOURCE_ENDPOINT)
  --plan               host and unhost: print the registry edits as JSON and
                       write nothing; the Panel applies them through its
                       own registry client. A declaration this command
                       writes itself reads third_party (no product title,
                       rank or routine complete tier)

A hosted model refuses in its own words: no_engine, not_permitted when no rule
lets the provider hold the card, insufficient and holders_refused when the card
could not be had, and unavailable for everything else.

models ps:
  --fresh        ask every host again instead of the router's last survey

A column the host does not report reads -. IDLE is the time since a request
last used the model; UNTIL is when the host unloads it, and reads - for a
model kept loaded with no time limit.

models unload MODEL:
  --host HOST    the host that holds the model; without it, the one host
                 "models ps" lists it on

The host waits for running calls, saves each conversation and stops the
model. The next request loads it again.

models lend:
  --to ENGINE    the registered engine to lend to, such as lmstudio
  --copy         make a copy where no link can be placed; it is counted and
                 listed as a copy, never as a link

Lending writes into another application's directory, so it is a right the
person permits once: abstraction.storage/lend on resource engine:<name>. The
first lend is refused not_permitted and puts the question where the person
answers it; the lend after the answer goes through. Nothing here reaches the
provider directly — every call travels through the runtime, which decides the
rule and forwards.

The engine's own list can keep naming a model after unlend, until that engine's
idle-unload timer fires. The ledger, not the engine's list, says whether a lend
is in force.

Every command accepts --endpoint, --timeout and --json. The endpoint is --endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the installed runtime.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.
For models offers, a named endpoint from --endpoint or ABSTRACTION_RUNTIME_ENDPOINT requires --runtime-program.

Exit codes: 0 done, 1 not now (runtime not resolved, transport failure or
unavailable), 2 misuse, 3 refused (not_permitted, unsupported_engine,
link_refused, already_lent, unknown_object, invalid), 4 unknown, 6 still
waiting (pending: confirm it in the OpenAbstractions popup).
`

func modelsCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "models: a command is required", "openabstractions models --help")
	}
	command := "models " + args[0]
	switch args[0] {
	case "pack":
		return oasetup.CommandMistake(diagnostics, "models pack is provided by the standalone modelpack tool", "modelpack --help")
	case "host", "unhost", "hosts":
		return modelsHostCommand(command, args[1:], output, diagnostics)
	case "ps":
		return modelsPsCommand(command, args[1:], output, diagnostics)
	case "unload":
		return modelsUnloadCommand(command, args[1:], output, diagnostics)
	case "offers":
		return modelsOffersCommand(command, args[1:], output, diagnostics)
	case "lend", "unlend", "lends":
	default:
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("models: no command called %q", args[0]), "openabstractions models --help")
	}
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	engine := flags.String("to", "", "engine to lend to")
	copy := flags.Bool("copy", false, "copy where no link can be placed")
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, modelsUsage, args[1:], err)
	}
	wantsName := command != "models lends"
	if wantsName != (len(positional) == 1) || len(positional) > 1 {
		if wantsName {
			switch command {
			case "models lend":
				return flagMistake(diagnostics, command, modelsUsage, "name exactly one object, as <store>/<id>")
			default:
				return flagMistake(diagnostics, command, modelsUsage, "name exactly one ledger entry")
			}
		}
		return flagMistake(diagnostics, command, modelsUsage, "takes no arguments")
	}
	store, object := "", ""
	if command == "models lend" {
		if *engine == "" {
			return flagMistake(diagnostics, command, modelsUsage, "--to names the engine")
		}
		var ok bool
		store, object, ok = strings.Cut(positional[0], "/")
		if !ok || store == "" || object == "" {
			return flagMistake(diagnostics, command, modelsUsage, "name the object as <store>/<id>, the way the inventory names it")
		}
	} else if *engine != "" {
		return flagMistake(diagnostics, command, modelsUsage, "--to belongs to models lend")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, modelsUsage, "--timeout must not be negative")
	}

	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, modelsUsage)
	if err != nil {
		return err
	}
	call, done := w.call()
	binding, err := machine.ResolveService(call, client.StorageLendContract, client.Requirements{})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	call, done = w.call()
	lending := lend.NewLendingClient(binding.Transport().WithDefaults(5*time.Minute, listen.DefaultMaxFrame).WithContext(call))
	defer done()
	failed := func(err error) error {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}

	switch command {
	case "models lend":
		result, err := lending.Lend(store, object, *engine, *copy)
		if err != nil {
			return failed(err)
		}
		if result.Outcome != lend.LendOutcomeLent {
			if options.asJSON {
				if err := writeJSON(output, result); err != nil {
					return err
				}
			}
			return refusal(command, result.Outcome.String(), result.Detail)
		}
		return credentialReport(output, options.asJSON, result,
			fmt.Sprintf("lent %s/%s to %s as %s (%s link %s); entry %s",
				result.Lend.Store, result.Lend.Object, result.Lend.Engine, result.Lend.Name,
				result.Lend.Kind, result.Lend.Link, result.Lend.ID))
	case "models unlend":
		result, err := lending.Unlend(positional[0])
		if err != nil {
			return failed(err)
		}
		if result.Outcome != lend.UnlendOutcomeUnlent {
			if options.asJSON {
				if err := writeJSON(output, result); err != nil {
					return err
				}
			}
			return refusal(command, result.Outcome.String(), result.Detail)
		}
		return credentialReport(output, options.asJSON, result,
			fmt.Sprintf("unlent %s; the engine may keep naming it until its own idle-unload timer fires", positional[0]))
	}

	var all []lend.Lend
	continuation := ""
	for pages := 0; pages < 64; pages++ {
		page, err := lending.Lends(continuation, lendingPageLimit)
		if err != nil {
			return failed(err)
		}
		if page.Outcome != lend.LendsOutcomePage {
			return refusal(command, page.Outcome.String(), "")
		}
		all = append(all, page.Lends...)
		if page.Complete {
			break
		}
		continuation = page.Continuation
	}
	if options.asJSON {
		return writeJSON(output, all)
	}
	return printLends(output, all)
}

// residentOutput is one loaded model as models ps prints it.
type residentOutput struct {
	Model    string   `json:"model"`
	Host     string   `json:"host"`
	Cards    []string `json:"cards,omitempty"`
	Bytes    int64    `json:"bytes,omitempty"`
	LastUsed string   `json:"last_used,omitempty"`
	UnloadAt string   `json:"unload_at,omitempty"`
}

// modelsNow is the clock models ps measures idle and until against.
var modelsNow = time.Now

func modelsOffersCommand(command string, args []string, output, diagnostics io.Writer) error {
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	profile := flags.String("profile", "", "model use (chat)")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, modelsUsage, args, err)
	}
	if len(positional) != 0 || *profile != "chat" || !options.asJSON {
		return flagMistake(diagnostics, command, modelsUsage, "give --profile chat and --json without positional arguments")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, modelsUsage, "--timeout must not be negative")
	}
	machine, source, err := options.verifiedMachine(diagnostics, command, modelsUsage)
	if err != nil {
		return err
	}
	w := newWaiting(options.budget)
	defer w.stop()
	call, done := w.call()
	routes, err := machine.ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	call, done = w.call()
	snapshot, err := routes.WithContext(call).Offer(routerclient.OfferRequest{Profile: *profile, Placement: routerwire.PlacementAny})
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	switch snapshot.Outcome {
	case routerwire.OfferOutcomeOffered:
		return writeJSON(output, snapshot)
	case routerwire.OfferOutcomeForbidden, routerwire.OfferOutcomeNotPermitted:
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s", command, snapshot.Outcome)}
	default:
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %s", command, snapshot.Outcome)}
	}
}

// modelsPsCommand prints the models each host holds loaded now, from the
// router's Hosts (router.thrift HostState.resident and residents).
func modelsPsCommand(command string, args []string, output, diagnostics io.Writer) error {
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
	fresh := flags.Bool("fresh", false, "ask every host again")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, modelsUsage, args, err)
	}
	if len(positional) > 0 {
		return flagMistake(diagnostics, command, modelsUsage, "takes no arguments")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, modelsUsage, "--timeout must not be negative")
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, modelsUsage)
	if err != nil {
		return err
	}
	endpoint, _ := resolveEndpoint(options.endpoint)
	call, done := w.call()
	routes, err := machine.ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return notResolvedEndpoint(command, endpoint, options.runtimeProgram, source, err)
	}
	call, done = w.call()
	snapshot, err := routes.WithContext(call).Hosts(*fresh)
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	residents := projectResidents(snapshot.Hosts)
	if options.asJSON {
		return writeJSON(output, residents)
	}
	return printResidents(output, residents, modelsNow())
}

// projectResidents lists each host's resident names in host order, each with
// the facts its host reported for it in residents.
func projectResidents(hosts []routerclient.HostState) []residentOutput {
	out := []residentOutput{}
	for _, h := range hosts {
		for _, name := range h.Resident {
			row := residentOutput{Model: name, Host: h.Host}
			for _, m := range h.Residents {
				if m.Model == name {
					row.Cards, row.Bytes, row.LastUsed, row.UnloadAt = m.Cards, m.Bytes, m.LastUsed, m.UnloadAt
					break
				}
			}
			out = append(out, row)
		}
	}
	return out
}

// printResidents writes the loaded models as a table, the way ollama ps
// does: model, host, card, size, idle time and until.
func printResidents(output io.Writer, residents []residentOutput, now time.Time) error {
	if len(residents) == 0 {
		_, err := fmt.Fprintln(output, "no model is loaded")
		return err
	}
	table := tabwriter.NewWriter(output, 0, 4, 3, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "MODEL\tHOST\tCARD\tSIZE\tIDLE\tUNTIL")
	for _, r := range residents {
		card, size, idle, until := "-", "-", "-", "-"
		if len(r.Cards) > 0 {
			card = strings.Join(r.Cards, ",")
		}
		if r.Bytes > 0 {
			size = gigabytes(r.Bytes)
		}
		if at, err := time.Parse(time.RFC3339Nano, r.LastUsed); err == nil {
			idle = roughDuration(now.Sub(at))
		}
		if at, err := time.Parse(time.RFC3339Nano, r.UnloadAt); err == nil {
			until = "now"
			if d := at.Sub(now); d >= time.Second {
				until = "in " + roughDuration(d)
			}
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Model, r.Host, card, size, idle, until)
	}
	return table.Flush()
}

// roughDuration is d in its two largest whole units: 45s, 3m 20s, 2h 5m.
func roughDuration(d time.Duration) string {
	d = max(d, 0).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// printLends writes the ledger as a table.
func printLends(output io.Writer, lends []lend.Lend) error {
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "ENTRY\tENGINE\tSTORE\tOBJECT\tNAME\tKIND\tSIZE\tCREATED\tLINK")
	for _, l := range lends {
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", l.ID, l.Engine, l.Store, l.Object, l.Name, l.Kind, l.Size, l.Created, l.Link)
	}
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintf(table, "lends: %d\n", len(lends))
	return table.Flush()
}
