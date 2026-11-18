package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
)

const inferenceUsage = `Usage: openabstractions inference <command>

Commands:
  server list          registered model servers, their state and each
                       credential's spend today
  server add <name> --base URL [--api KIND --credential NAME] [--modalities LIST] [budget]
                       add a model server at the listed configuration
                       revision; also writes the complete rule on
                       host:<name> for the command line and the Panel, and
                       for a hosted server the runtime's own apply rule on
                       its credential, if the credential is already
                       registered; server list writes that same rule when
                       the credential is registered after this command
  server remove <name> remove a model server
  key issue --for PROGRAM [--credential NAME]
                       mint the gateway key for one program and print it
                       once; set it as that program's API key
  key revoke --for PROGRAM
                       destroy the program's key; the gateway refuses it next
  key list             every gateway key: program, credential, state; never
                       a key
  audit                retained inference decisions from both routes, with the
                       proof level each caller was bound at
  gateway status       the inference gateway setting, and whether the gateway
                       listens now
  gateway on [--address 127.0.0.1:PORT]
                       open the gateway on the running runtime and keep it
                       open across restarts (default address: the recorded
                       one, or 127.0.0.1:8793)
  gateway off          close the gateway and every gateway connection, and
                       keep it closed across restarts

server add:
  --base URL           a local server's address (http://127.0.0.1:11434), or a
                       hosted API root (https://openrouter.ai/api/v1); plain
                       http only on loopback; a local URL alone records an
                       unverified entry
  --api KIND           makes the server hosted: openai-compatible,
                       anthropic-messages, openai-realtime,
                       deepgram-prerecorded, elevenlabs-stream,
                       stability-v2beta, fal-queue, replicate-predictions or
                       <owner>/<name>@<n>; without it the name is a local
                       kind: ollama, lmstudio or lemonade
  --credential NAME    the registered credential the service applies to it;
                       the runtime surveys the server under its own program,
                       and that program also needs an apply rule on the
                       credential (server add writes it when the credential
                       is already registered, server list when the
                       credential is registered after this command)
  --modalities LIST    comma-separated modalities the server serves: chat,
                       embed, transcription, speech, image, live or
                       <owner>/<name>@<n> (default: all six for
                       openai-compatible and the local kinds, and the API's
                       own table for every other API: live for
                       openai-realtime, transcription for
                       deepgram-prerecorded, speech for elevenlabs-stream,
                       image for stability-v2beta, fal-queue and
                       replicate-predictions, chat for anthropic-messages);
                       the router picks only a server serving the requested
                       modality
  --tokens-per-day N   the credential's daily token budget
  --micros-per-day N   the credential's daily spend budget in currency
                       millionths

Old names, accepted until the next release: host for server, --wire for
--api, --profiles for --modalities.

key issue:
  --for PROGRAM        the absolute executable path the gateway requires of
                       the peer presenting the key (python.exe is every
                       script it runs)
  --credential NAME    let the gateway's requests for this program spend
                       under a hosted credential; without it they stay
                       local-only

audit:
  --cursor N           start at sequence N (default: the oldest retained)
  --limit N            print at most N entries (default: all)

The gateway is closed by default and listens on 127.0.0.1 only. gateway on
opens it on an installed runtime; openabstractions serve runtime --gateway
127.0.0.1:<port> opens it for one foreground runtime without changing the
setting. A program with a key still needs abstraction.inference/complete on
the server, and abstraction.credentials/apply on a hosted credential:
  openabstractions rights grant --for inference --program PROGRAM --host NAME

A hosted server's survey runs under the runtime's own program. When a missing
apply rule refuses that survey, server list shows the server down with reason
"credential:<outcome> for <program>", naming the program the rule is
missing for.

Every command accepts --endpoint, --timeout and --json. The endpoint is
--endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the
installed runtime. --timeout D is a deadline for the whole command.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.

Exit codes: 0 done, 1 not now (runtime not resolved, transport failure or
unavailable), 2 misuse, 3 refused (forbidden, conflict, invalid,
no_secure_store), 4 unknown.
`

func inferenceCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, inferenceUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "inference: a command is required", "openabstractions inference --help")
	}
	group := args[0]
	if group == "host" {
		// server's old name (RENAME-PLAN §3, Panel and command line step 12),
		// accepted for one release; messages name the new one.
		group = "server"
	}
	command := "inference " + group
	rest := args[1:]
	switch group {
	case "server", "key", "gateway":
		if len(rest) > 0 && oasetup.IsHelp(rest[0]) {
			_, err := io.WriteString(output, inferenceUsage)
			return err
		}
		if len(rest) == 0 {
			return oasetup.CommandMistake(diagnostics, command+": a command is required", "openabstractions inference --help")
		}
		command += " " + rest[0]
		switch command {
		case "inference server list", "inference server add", "inference server remove", "inference key issue", "inference key revoke", "inference key list",
			"inference gateway status", "inference gateway on", "inference gateway off":
		default:
			return oasetup.CommandMistake(diagnostics, fmt.Sprintf("%s: no such command", command), "openabstractions inference --help")
		}
		rest = rest[1:]
	case "audit":
	default:
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("inference: no command called %q", args[0]), "openabstractions inference --help")
	}
	if oasetup.ContainsHelp(rest) {
		_, err := io.WriteString(output, inferenceUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	base := flags.String("base", "", "model server address")
	// --wire and --profiles are --api's and --modalities' old names,
	// accepted for one release (RENAME-PLAN §3, step 12; D62, D82).
	apiKind := flags.String("api", "", "the hosted server's API")
	flags.StringVar(apiKind, "wire", "", "old name of --api")
	credential := flags.String("credential", "", "credential name")
	tokens := flags.Int64("tokens-per-day", 0, "daily token budget")
	micros := flags.Int64("micros-per-day", 0, "daily spend budget in currency millionths")
	modalities := flags.String("modalities", "", "comma-separated modalities the server serves")
	flags.StringVar(modalities, "profiles", "", "old name of --modalities")
	program := flags.String("for", "", "program path")
	cursor := flags.Int64("cursor", 0, "audit start sequence")
	limit := flags.Int("limit", 0, "audit entries to print")
	address := flags.String("address", "", "inference gateway address, 127.0.0.1:PORT")
	positional, err := parsePositional(flags, rest)
	if err != nil {
		return badFlag(flags, diagnostics, command, inferenceUsage, rest, err)
	}
	wantsName := command == "inference server add" || command == "inference server remove"
	if wantsName != (len(positional) == 1) || len(positional) > 1 {
		if wantsName {
			return flagMistake(diagnostics, command, inferenceUsage, "name exactly one model server")
		}
		return flagMistake(diagnostics, command, inferenceUsage, "takes no arguments")
	}
	if options.budget < 0 || *tokens < 0 || *micros < 0 || *cursor < 0 || *limit < 0 {
		return flagMistake(diagnostics, command, inferenceUsage, "--timeout, budgets, --cursor and --limit must not be negative")
	}
	if *address != "" && (command != "inference gateway on" || gatewayAddress(*address) != nil) {
		return flagMistake(diagnostics, command, inferenceUsage, "--address is for gateway on and names 127.0.0.1:PORT")
	}
	needsProgram := command == "inference key issue" || command == "inference key revoke"
	if needsProgram && !identity.ValidSubjectProgram(*program) {
		return flagMistake(diagnostics, command, inferenceUsage, "--for must name an absolute executable path or msix:<package family>")
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, inferenceUsage)
	if err != nil {
		return err
	}
	call, done := w.call()
	operator, err := machine.ResolveInferenceOperator(call, client.Requirements{})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	transport := func(err error) error {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	switch command {
	case "inference server list":
		call, done := w.call()
		list, err := operator.WithContext(call).Hosts()
		done()
		if err != nil {
			return transport(err)
		}
		if list.Outcome != iclient.ListOutcomePage {
			return refusal(command, list.Outcome.String(), "")
		}
		if options.asJSON {
			return writeJSON(output, list)
		}
		table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintln(table, "NAME\tCLASS\tKIND\tBASE\tCREDENTIAL\tMODALITIES\tREGISTERED BY\tUP\tSPEND TODAY\tBUDGET")
		for _, h := range list.Hosts {
			class, spend, ceiling := "local", "", ""
			if h.Entry.Hosted {
				class = "hosted"
			}
			if h.Spend != nil {
				spend = fmt.Sprintf("%d tokens, %d micros", h.Spend.Tokens, h.Spend.Micros)
			}
			if c := h.Entry.Ceiling; c != nil {
				ceiling = fmt.Sprintf("%d tokens, %d micros", c.TokensPerDay, c.MicrosPerDay)
			}
			up := "up"
			if !h.Up {
				why := h.Why
				if h.Entry.DeclaredBy == declaredByOperator && !h.Entry.Hosted && why == "engine:unverified:"+h.Entry.Name {
					if platform := localHostPlatformRefusal(); platform != "" {
						why = platform
					} else if runtime.GOOS == "windows" {
						why = "Let the server register with OpenAbstractions."
					}
				}
				up = "down: " + why
			}
			//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", h.Entry.Name, class, h.Entry.Kind, h.Entry.Base, h.Entry.Credential,
				strings.Join(h.Entry.Profiles, ","), h.Entry.DeclaredBy, up, spend, ceiling)
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "revision: %s\n", list.Revision)
		return table.Flush()
	case "inference server add", "inference server remove":
		call, done := w.call()
		list, err := operator.WithContext(call).Hosts()
		done()
		if err != nil {
			return transport(err)
		}
		if list.Outcome != iclient.ListOutcomePage {
			return refusal(command, list.Outcome.String(), "reading the configuration revision")
		}
		name := positional[0]
		call, done = w.call()
		var change iclient.HostChange
		if command == "inference server add" {
			entry := iclient.HostEntry{Name: name, Hosted: *apiKind != "", Kind: *apiKind, Base: *base, Credential: *credential, Profiles: splitList(*modalities)}
			if !entry.Hosted {
				entry.Kind = name
			}
			if *tokens > 0 || *micros > 0 {
				entry.Ceiling = &iclient.CeilingLimit{TokensPerDay: *tokens, MicrosPerDay: *micros}
			}
			change, err = operator.WithContext(call).AddHost(list.Revision, entry)
		} else {
			change, err = operator.WithContext(call).RemoveHost(list.Revision, name)
		}
		done()
		if err != nil {
			return transport(err)
		}
		if change.Outcome != iclient.EditOutcomeApplied {
			// A host add from the command line is a request the person
			// confirms (architect ruling (3) of 2026-11-22).
			if handled, err := followPendingEdit(w.ctx, machine, command, change.Reason); handled {
				if err == nil {
					return credentialReport(output, options.asJSON, change, fmt.Sprintf("%s %s; allowed", strings.TrimPrefix(command, "inference server "), name))
				}
				return err
			}
			return refusal(command, change.Outcome.String(), change.Reason)
		}
		text := fmt.Sprintf("%s %s; configuration revision %s", strings.TrimPrefix(command, "inference server "), name, change.Revision)
		if change.Reason != "" {
			text += "\nnot every rule was written: " + change.Reason
		}
		return credentialReport(output, options.asJSON, change, text)
	case "inference gateway status", "inference gateway on", "inference gateway off":
		call, done := w.call()
		state, err := operator.WithContext(call).Gateway()
		done()
		if err != nil {
			return transport(err)
		}
		if state.Outcome != iclient.ListOutcomePage {
			return refusal(command, state.Outcome.String(), "")
		}
		if command != "inference gateway status" {
			call, done = w.call()
			change, err := operator.WithContext(call).SetGateway(state.Revision, command == "inference gateway on", *address)
			done()
			if err != nil {
				return transport(err)
			}
			if change.Outcome != iclient.EditOutcomeApplied {
				return refusal(command, change.Outcome.String(), change.Reason)
			}
			call, done = w.call()
			state, err = operator.WithContext(call).Gateway()
			done()
			if err != nil {
				return transport(err)
			}
			if state.Outcome != iclient.ListOutcomePage {
				return refusal(command, state.Outcome.String(), "")
			}
		}
		if options.asJSON {
			return writeJSON(output, state)
		}
		setting := "off"
		if state.Open {
			setting = "on at " + state.Address
		}
		now := "closed"
		if state.Listening {
			now = fmt.Sprintf("listening on http://%s/v1 (OpenAI) and http://%s (Anthropic)", state.ListeningAddress, state.ListeningAddress)
		} else if state.Why != "" {
			now = "closed: " + state.Why
		}
		_, err = fmt.Fprintf(output, "setting: %s\nwindow:  %s\nrevision: %s\n", setting, now, state.Revision)
		return err
	case "inference key issue":
		var issued iclient.KeyIssued
		// A yes to the Linux file store question writes the choice the
		// runtime reads at its next call; the key is issued once more.
		for {
			call, done := w.call()
			var err error
			issued, err = operator.WithContext(call).IssueKey(filepath.Clean(*program), *credential)
			done()
			if err != nil {
				return transport(err)
			}
			if issued.Outcome == iclient.EditOutcomeApplied {
				break
			}
			chosen, reason := chooseLinuxFileStore(output, diagnostics, issued.Outcome.String(), issued.Reason, "")
			if !chosen {
				return refusal(command, issued.Outcome.String(), reason)
			}
		}
		// A key minted for a script host shows the script-host warning
		// (architect ruling 40, 2026-11-24).
		warning, scriptHost := "", false
		if issued.Record != nil {
			_, warning, scriptHost = asks.ScriptHostWarning(issued.Record.Program, asks.Publisher{})
		}
		if options.asJSON {
			if scriptHost {
				return writeJSON(output, struct {
					iclient.KeyIssued
					Warning string
				}{issued, warning})
			}
			return writeJSON(output, issued)
		}
		_, err = fmt.Fprintf(output, "%s\n\nThis key is shown once. Give it to %s as its API key (OPENAI_API_KEY, ANTHROPIC_API_KEY or its own setting), with the window's base URL as its base URL.\n", issued.Key, issued.Record.Program)
		if err == nil && scriptHost {
			_, err = fmt.Fprintln(output, warning)
		}
		return err
	case "inference key revoke":
		call, done := w.call()
		revoked, err := operator.WithContext(call).RevokeKey(filepath.Clean(*program))
		done()
		if err != nil {
			return transport(err)
		}
		if revoked.Outcome != iclient.EditOutcomeApplied {
			return refusal(command, revoked.Outcome.String(), "")
		}
		return credentialReport(output, options.asJSON, revoked, "revoked the key of "+*program)
	case "inference key list":
		call, done := w.call()
		list, err := operator.WithContext(call).Keys()
		done()
		if err != nil {
			return transport(err)
		}
		if list.Outcome != iclient.ListOutcomePage {
			return refusal(command, list.Outcome.String(), "")
		}
		if options.asJSON {
			return writeJSON(output, list)
		}
		table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintln(table, "PROGRAM\tSTATE\tCREDENTIAL\tISSUED\tISSUED BY")
		for _, k := range list.Keys {
			//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", k.Program, k.State, k.Credential, time.UnixMilli(k.IssuedUnixMs).UTC().Format(time.RFC3339), k.IssuedBy)
		}
		return table.Flush()
	case "inference audit":
		entries, next, err := readAudit(*cursor, *limit, func(next int64) (iclient.AuditPage, error) {
			call, done := w.call()
			defer done()
			return operator.WithContext(call).Audit(next, 256)
		}, func() error { return requestAuditRead(machine, source, w, command, diagnostics) })
		if err != nil {
			var refused auditRefused
			if errors.As(err, &refused) {
				return refusal(command, string(refused), "")
			}
			if _, isExit := err.(*oasetup.ExitError); isExit {
				return err
			}
			return transport(err)
		}
		if *limit > 0 && len(entries) > *limit {
			entries = entries[:*limit]
		}
		if options.asJSON {
			return writeJSON(output, map[string]any{"entries": entries, "next": next})
		}
		table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintln(table, "SEQ\tTIME\tROUTE\tRUNG\tPROGRAM\tHOST\tMODEL\tCREDENTIAL\tOUTCOME\tREASON\tTOKENS IN/OUT")
		for _, e := range entries {
			//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
			fmt.Fprintf(table, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d/%d\n", e.Sequence, time.UnixMilli(e.UnixMs).UTC().Format(time.RFC3339), e.Route, e.Rung,
				e.Program, e.Host, e.Model, e.Credential, e.Outcome, e.Reason, e.TokensIn, e.TokensOut)
		}
		return table.Flush()
	}
	return nil
}
