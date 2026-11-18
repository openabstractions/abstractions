package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/client"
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
  models host <store>/<id> --engine PATH [--as NAME] [--embeddings] [--content DIGEST]
                       declare that object as hosted: the model host serves it
                       as a model of its own, loaded once, under a lease
  models host --engine PATH
                       declare the hosted models again with that engine
  models host --video-model SET (--video-engine PATH | --get [--credential NAME] |
              --video-kind torch --torch-python PATH --torch-source DIR)
              [--image-model SET]
  models host --image-model SET --torch-python PATH
                       set the video and image engine: an sd-server video on
                       the model host, the Diffusers sets on the Diffusers
                       provider (pytorchd); with an object, both in one
                       command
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
  --engine PATH        absolute path of the llama-server that
                       "modelhostd engine install --archive ZIP" staged from
                       the pinned llama.cpp release's archive. Nothing is
                       bundled and nothing is downloaded. The model host
                       proves the folder against its pin before the
                       declaration is written, and refuses any other engine
                       engine:none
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
  --engine-arg ARG     one extra llama-server argument; repeatable. The model
                       host passes only its reviewed list and engine check
                       refuses any other option by name before declaring
  --state DIR          the model host's state folder, where engine install
                       recorded the engine; passed to engine check and to the
                       declared provider. The provider's default otherwise.
                       The Diffusers provider keeps its own in DIR\pytorch
  --program PATH       the model host provider; beside this command by default
  --pytorch-program PATH
                       the Diffusers provider, pytorchd; beside this command by
                       default
  --video-model SET    a video model set the provider serves for profile video
                       (fastwan2.2-ti2v-5b, hummingbird-xt-i2v, ltx-2.5)
  --video-kind KIND    sdcpp (the default) or torch, the engine the video
                       runs on; a change of kind drops what only the other
                       kind reads
  --video-engine PATH  sdcpp: the sd-server that "modelhostd engine install
                       --kind sdcpp" staged
  --get                sdcpp: get the pinned sd-server and every file of the
                       --video-model set through download jobs by SHA-256,
                       stage and place them, then declare; in place of
                       --video-engine
  --credential NAME    with --get: a registered Hugging Face credential for
                       a gated publisher's files
  --torch-python PATH, --torch-source DIR
                       torch: the reviewed venv's python and AMD's
                       Hummingbird-XT infer folder; an image set alone needs
                       the python only. A torch video and an image set are
                       the Diffusers provider's own declaration, pytorch
  --video-model-option NAME=VALUE
                       torch: one model set option, such as decode-dtype=bf16
  --image-model SET    an image model set the Diffusers provider serves for
                       profile image (flux2-klein-4b), alone or beside a
                       --video-kind torch video; never beside sd-server
  --card N             the card the engines load into; 0 by default
                       Each engine is proven before declaring, with
                       "modelhostd engine check" or "pytorchd engine check".
                       Every setting is kept in one declaration per
                       provider, replaced in place; a run that would change
                       nothing writes nothing. A model host declaration that
                       still carries the Diffusers options moves them to the
                       Diffusers provider's on the next run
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

models lend:
  --to ENGINE    the engine to lend to: lmstudio, lemonade or comfyui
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
	if len(args) > 0 && isHelp(args[0]) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	if len(args) == 0 {
		return commandMistake(diagnostics, "models: a command is required", "openabstractions models --help")
	}
	command := "models " + args[0]
	switch args[0] {
	case "pack":
		return commandMistake(diagnostics, "models pack is provided by the standalone modelpack tool", "modelpack --help")
	case "host", "unhost", "hosts":
		return modelsHostCommand(command, args[1:], output, diagnostics)
	case "ps":
		return modelsPsCommand(command, args[1:], output, diagnostics)
	case "offers":
		return modelsOffersCommand(command, args[1:], output, diagnostics)
	case "lend", "unlend", "lends":
	default:
		return commandMistake(diagnostics, fmt.Sprintf("models: no command called %q", args[0]), "openabstractions models --help")
	}
	if containsHelp(args[1:]) {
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
	failed := func(err error) error { return &exitError{exitNotResolved, fmt.Errorf("%s: %w", command, err)} }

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
	if containsHelp(args) {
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
	snapshot, err := routes.OfferContext(call, routerclient.OfferRequest{Profile: *profile, Placement: routerwire.PlacementAny})
	done()
	if err != nil {
		return &exitError{exitNotResolved, fmt.Errorf("%s: %w", command, err)}
	}
	switch snapshot.Outcome {
	case routerwire.OfferOutcomeOffered:
		return writeJSON(output, snapshot)
	case routerwire.OfferOutcomeForbidden, routerwire.OfferOutcomeNotPermitted:
		return &exitError{exitRefusedCall, fmt.Errorf("%s: %s", command, snapshot.Outcome)}
	default:
		return &exitError{exitNotResolved, fmt.Errorf("%s: %s", command, snapshot.Outcome)}
	}
}

// modelsPsCommand prints the models each host holds loaded now, from the
// router's Hosts (router.thrift HostState.resident and residents).
func modelsPsCommand(command string, args []string, output, diagnostics io.Writer) error {
	if containsHelp(args) {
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
		return notResolvedEndpoint(command, endpoint, source, err)
	}
	call, done = w.call()
	snapshot, err := routes.HostsContext(call, *fresh)
	done()
	if err != nil {
		return &exitError{exitNotResolved, fmt.Errorf("%s: %w", command, err)}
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
