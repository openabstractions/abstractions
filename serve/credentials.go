package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

var credentialsUsage = strings.Replace(credentialsUsageTemplate, "{consumers}", consumerHelp(), 1)

const credentialsUsageTemplate = `Usage: openabstractions credentials <command>

Commands:
  add <name> --target HOST --for CONSUMER [options]
                       register a secret by name in this account
  list                 names, kinds, states, targets and consumers; never values
  rotate <name>        replace the secret of a registered name
  revoke <name>        destroy the secret and keep a tombstone
  allow <name> --program PATH [--deny]
                       let a program's work apply the credential, or deny it
  audit                the retained registration and application events
  backend file|secret-service --state-dir DIR
                       Linux: choose the runtime's store for that state directory

add options:
  --target HOST        a host the secret may be sent to, covering its
                       subdomains; repeatable, at least one
  --for CONSUMER       a service contract that may apply it, repeatable;
                       --for inference names every hosted-model consumer
                       (marked *):
{consumers}  --kind bearer|header bearer sends Authorization: Bearer <secret> (default)
  --header NAME        the header kind header sends
  --expires TIME       RFC 3339 expiry; rotate clears or replaces it
  --use-by PATH        also allow this program to apply it; repeatable

The secret is read from stdin with --from-stdin, or from the terminal with
echo off. It is never accepted as an argument: a command line is readable by
every process of this user. add, rotate and revoke print no secret, and no
command can read one back.

Every command accepts --endpoint, --timeout and --json. The endpoint is --endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the installed runtime.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.
For add and rotate, a named endpoint requires --runtime-program PATH.

Exit codes: 0 done, 1 not now (runtime not resolved, transport failure or
unavailable: repeat later), 2 misuse, 3 refused (conflict, invalid,
forbidden, no_secure_store, ...).
`

func validCredentialName(name string) bool { return credentials.ValidName(name) }

// inferenceConsumer reports whether a seeded consumer serves hosted models:
// the six inference modalities and the router's hosted model listing.
func inferenceConsumer(consumer string) bool {
	return strings.HasPrefix(consumer, "abstraction.inference/") || consumer == "abstraction.router/router@1"
}

// consumerHelp lists the generated consumers seed, one per line, so the help
// and the wire definition name the same consumers.
func consumerHelp() string {
	var b strings.Builder
	for _, consumer := range cwire.Consumers {
		mark := " "
		if inferenceConsumer(consumer) {
			mark = "*"
		}
		fmt.Fprintf(&b, "                     %s %s\n", mark, consumer)
	}
	return b.String()
}

// expandConsumers replaces each --for inference with the hosted-model
// consumers of the seed and drops repeats, keeping first-seen order.
func expandConsumers(values []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(consumer string) {
		if !seen[consumer] {
			seen[consumer] = true
			out = append(out, consumer)
		}
	}
	for _, value := range values {
		if value != "inference" {
			add(value)
			continue
		}
		for _, consumer := range cwire.Consumers {
			if inferenceConsumer(consumer) {
				add(consumer)
			}
		}
	}
	return out
}

// repeated collects a repeatable flag.
type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ",") }
func (r *repeated) Set(v string) error { *r = append(*r, v); return nil }

// secretSource reads a secret from stdin or a terminal prompt with echo off.
type secretSource struct {
	stdin     io.Reader
	fromStdin bool
	prompt    func(io.Writer) ([]byte, error)
}

func (s secretSource) read(diagnostics io.Writer, command, usage string) ([]byte, error) {
	if s.fromStdin {
		data, err := io.ReadAll(io.LimitReader(s.stdin, credentials.MaxSecretBytes+3))
		if err != nil {
			return nil, err
		}
		data = trimLineEnd(data)
		if len(data) == 0 || len(data) > credentials.MaxSecretBytes {
			return nil, flagMistake(diagnostics, command, usage, fmt.Sprintf("the secret on stdin must be 1..%d bytes", credentials.MaxSecretBytes))
		}
		return data, nil
	}
	if s.prompt == nil {
		return nil, flagMistake(diagnostics, command, usage, "no terminal to prompt on; pass --from-stdin and write the secret to stdin")
	}
	data, err := s.prompt(diagnostics)
	if err != nil {
		return nil, flagMistake(diagnostics, command, usage, fmt.Sprintf("no terminal to prompt on (%v); pass --from-stdin", err))
	}
	data = trimLineEnd(data)
	if len(data) == 0 {
		return nil, flagMistake(diagnostics, command, usage, "empty secret")
	}
	return data, nil
}

// trimLineEnd drops one trailing line ending, the one a shell or prompt adds.
func trimLineEnd(data []byte) []byte {
	if n := len(data); n > 0 && data[n-1] == '\n' {
		data = data[:n-1]
		if n := len(data); n > 0 && data[n-1] == '\r' {
			data = data[:n-1]
		}
	}
	return data
}

func credentialsCommand(args []string, stdin io.Reader, output, diagnostics io.Writer) error {
	return credentialsCommandWithInstallation(args, stdin, output, diagnostics, credentialInstallation{
		selectRuntime: bootstrap.SelectInstalled,
		activate:      bootstrap.ActivateInstalled,
	})
}

func credentialsCommandWithInstallation(args []string, stdin io.Reader, output, diagnostics io.Writer, installation credentialInstallation) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, credentialsUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "credentials: a command is required", "openabstractions credentials --help")
	}
	switch args[0] {
	case "add", "list", "rotate", "revoke", "allow", "audit", "backend":
	default:
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("credentials: no command called %q", args[0]), "openabstractions credentials --help")
	}
	command := "credentials " + args[0]
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, credentialsUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	var targets, consumers, useBy repeated
	flags.Var(&targets, "target", "host the secret may be sent to; repeatable")
	flags.Var(&consumers, "for", "service contract that may apply it, or inference; repeatable")
	flags.Var(&useBy, "use-by", "program allowed to apply it; repeatable")
	kind := flags.String("kind", "bearer", "bearer or header")
	header := flags.String("header", "", "header name for kind header")
	expires := flags.String("expires", "", "RFC 3339 expiry")
	fromStdin := flags.Bool("from-stdin", false, "read the secret from stdin")
	program := flags.String("program", "", "program path for allow")
	deny := flags.Bool("deny", false, "with allow, record an explicit deny")
	stateDir := flags.String("state-dir", "", "with backend, the runtime's state directory")
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, credentialsUsage, args[1:], err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, credentialsUsage, "--timeout must not be negative")
	}
	wantsName := args[0] != "list" && args[0] != "audit"
	if wantsName != (len(positional) == 1) || len(positional) > 1 {
		if wantsName {
			return flagMistake(diagnostics, command, credentialsUsage, "name exactly one credential")
		}
		return flagMistake(diagnostics, command, credentialsUsage, "takes no arguments")
	}
	name := ""
	if wantsName {
		name = positional[0]
		if args[0] != "backend" && !validCredentialName(name) {
			return flagMistake(diagnostics, command, credentialsUsage, fmt.Sprintf("%q must be 1-64 characters from A-Z, a-z, 0-9, _, - and .", name))
		}
	}
	secrets := secretSource{stdin: stdin, fromStdin: *fromStdin, prompt: promptSecret}
	switch args[0] {
	case "backend":
		return credentialsBackend(output, diagnostics, name, *stateDir)
	case "add":
		reg := cwire.Registration{Name: name, Kind: *kind, Header: *header, Scope: cwire.Scope{Targets: targets, Consumers: expandConsumers(consumers)}}
		if len(targets) == 0 || len(consumers) == 0 {
			return flagMistake(diagnostics, command, credentialsUsage, "give at least one --target and one --for")
		}
		if *expires != "" {
			at, err := time.Parse(time.RFC3339, *expires)
			if err != nil {
				return flagMistake(diagnostics, command, credentialsUsage, fmt.Sprintf("--expires %q is not RFC 3339", *expires))
			}
			reg.Expires = cwire.FormatTimestamp(at)
		}
		programs, err := absolutePrograms(diagnostics, command, credentialsUsage, useBy)
		if err != nil {
			return err
		}
		preflight := newWaiting(options.budget)
		selected, err := installation.bind(preflight.ctx, options, diagnostics, command)
		if err != nil {
			preflight.stop()
			return err
		}
		manager, holder, err := selected.storeRoute(command, preflight)
		if expired := preflight.ctx.Err(); err == nil && expired != nil {
			err = notResolved(command, selected.source, expired)
		}
		preflight.stop()
		if err != nil {
			return err
		}
		secret, err := secrets.read(diagnostics, command, credentialsUsage)
		if err != nil {
			return err
		}
		defer clear(secret)
		reg.Secret = secret
		w := newWaiting(options.budget)
		defer w.stop()
		var write credentialWrite
		// A yes to the Linux file store question writes the choice the
		// runtime reads at its next call; the write is made once more.
		for {
			if holder == nil {
				call, done, wait := w.unlockCall()
				result, err := cwire.NewManagerClient(manager.WithContext(call)).Store("", reg, wait)
				done()
				if err != nil {
					return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
				}
				write = credentialWrite{result.Outcome.String(), result.Revision, storeReason(result.AvailabilityCause, result.UnlockPrompt, result.RetryAfterMs) + waitsForYou(result.Refusal), result.Current}
			} else {
				call, done := w.call()
				result, err := holder.WithContext(call).Store("", reg)
				done()
				if err != nil {
					return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
				}
				write = credentialWrite{result.Outcome.String(), result.Revision, "", result.Current}
			}
			if write.outcome == "stored" {
				break
			}
			chosen, reason := chooseLinuxFileStore(output, diagnostics, write.outcome, write.reason, *stateDir)
			if !chosen {
				return refusal(command, write.outcome, reason)
			}
		}
		if len(programs) != 0 {
			account, err := user.Current()
			if err != nil {
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: account unavailable: %w", command, err)}
			}
			for _, p := range programs {
				if err := setApplyRuleOn(selected.machine, selected.source, w, command, account.Uid, name, p, true); err != nil {
					return err
				}
			}
		}
		return credentialReport(output, options.asJSON, write.current, fmt.Sprintf("stored %s revision %s", name, write.revision))
	case "rotate", "revoke":
		var selected credentialWriteRuntime
		var holder *cwire.HolderClient
		var err error
		w := newWaiting(options.budget)
		defer w.stop()
		if args[0] == "rotate" {
			selected, err = installation.bind(w.ctx, options, diagnostics, command)
			if err != nil {
				return err
			}
			binding, bindErr := selected.firstBinding(w, client.CredentialsHolderContract)
			if bindErr != nil {
				return notResolved(command, selected.source, bindErr)
			}
			holder = cwire.NewHolderClient(binding.Transport())
		} else {
			machine, source, selectErr := options.machine(diagnostics, command, credentialsUsage)
			if selectErr != nil {
				return selectErr
			}
			holder, err = resolveCredentialHolder(machine, source, command, w)
			if err != nil {
				return err
			}
		}
		current, err := findCredential(w, holder, command, name)
		if err != nil {
			return err
		}
		if args[0] == "revoke" {
			call, done := w.call()
			result, err := holder.WithContext(call).Revoke(current.Revision, name)
			done()
			if err != nil {
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			if result.Outcome != cwire.RevokeOutcomeRevoked {
				return refusal(command, result.Outcome.String(), "")
			}
			return credentialReport(output, options.asJSON, result, fmt.Sprintf("revoked %s revision %s", name, result.Revision))
		}
		rotation := cwire.Rotation{Name: name}
		if *expires != "" {
			at, err := time.Parse(time.RFC3339, *expires)
			if err != nil {
				return flagMistake(diagnostics, command, credentialsUsage, fmt.Sprintf("--expires %q is not RFC 3339", *expires))
			}
			rotation.Expires = cwire.FormatTimestamp(at)
		}
		manager, managerErr := selected.binding(w, managerContract)
		if managerErr != nil && !olderCredentialManager(managerErr) {
			return notResolved(command, selected.source, managerErr)
		}
		if err := w.ctx.Err(); err != nil {
			return notResolved(command, selected.source, err)
		}
		secret, err := secrets.read(diagnostics, command, credentialsUsage)
		if err != nil {
			return err
		}
		defer clear(secret)
		rotation.Secret = secret
		var write credentialWrite
		if managerErr == nil {
			call, done, wait := w.unlockCall()
			result, err := cwire.NewManagerClient(credentialManagerTransport(manager).WithContext(call)).Rotate(current.Revision, rotation, wait)
			done()
			if err != nil {
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			write = credentialWrite{result.Outcome.String(), result.Revision, storeReason(result.AvailabilityCause, result.UnlockPrompt, result.RetryAfterMs) + waitsForYou(result.Refusal), result.Current}
		} else {
			// A runtime that predates manager@1 serves holder@1.
			call, done := w.call()
			result, err := holder.WithContext(call).Rotate(current.Revision, rotation)
			done()
			if err != nil {
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			write = credentialWrite{result.Outcome.String(), result.Revision, "", result.Current}
		}
		if write.outcome != "rotated" {
			return refusal(command, write.outcome, write.reason)
		}
		return credentialReport(output, options.asJSON, write.current, fmt.Sprintf("rotated %s revision %s", name, write.revision))
	case "allow":
		programs, err := absolutePrograms(diagnostics, command, credentialsUsage, repeated{*program})
		if err != nil || *program == "" {
			return flagMistake(diagnostics, command, credentialsUsage, "--program must name an absolute executable path")
		}
		w := newWaiting(options.budget)
		defer w.stop()
		if err := setApplyRule(options, w, diagnostics, command, name, programs[0], !*deny); err != nil {
			return err
		}
		verb := "allowed"
		if *deny {
			verb = "denied"
		}
		return credentialReport(output, options.asJSON, map[string]string{"name": name, "program": programs[0], "rule": verb}, fmt.Sprintf("%s %s for %s", verb, name, programs[0]))
	case "list":
		holder, w, err := resolveHolder(options, diagnostics, command)
		if err != nil {
			return err
		}
		defer w.stop()
		records, limits, err := listCredentials(w, holder, command)
		if err != nil {
			return err
		}
		if options.asJSON {
			return writeJSON(output, map[string]any{"limits": limits, "records": records})
		}
		table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintln(table, "NAME\tKIND\tSTATE\tREVISION\tTARGETS\tCONSUMERS")
		for _, r := range records {
			//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Kind, r.State, r.Revision, strings.Join(r.Scope.Targets, ","), strings.Join(r.Scope.Consumers, ","))
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "store: %s\n", limits.SecureStore)
		return table.Flush()
	case "audit":
		holder, w, err := resolveHolder(options, diagnostics, command)
		if err != nil {
			return err
		}
		defer w.stop()
		var entries []cwire.AuditEntry
		cursor := ""
		for {
			call, done := w.call()
			page, err := holder.WithContext(call).Audit(cursor, 256)
			done()
			if err != nil {
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			if page.Outcome != cwire.PageOutcomePage {
				return refusal(command, page.Outcome.String(), "")
			}
			entries = append(entries, page.Entries...)
			if page.AtEnd || page.Next == cursor {
				break
			}
			cursor = page.Next
		}
		if options.asJSON {
			return writeJSON(output, map[string]any{"entries": entries})
		}
		table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintln(table, "TIME\tEVENT\tNAME\tOUTCOME\tCONSUMER\tTARGET\tPROGRAM")
		for _, e := range entries {
			program := ""
			if e.Subject != nil {
				program = e.Subject.Program
			}
			//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Time, e.Event, e.Name, e.Outcome, e.Consumer, e.Target, program)
		}
		return table.Flush()
	}
	return nil
}

func resolveHolder(options serviceOptions, diagnostics io.Writer, command string) (*cwire.HolderClient, *waiting, error) {
	machine, source, err := options.machine(diagnostics, command, credentialsUsage)
	if err != nil {
		return nil, nil, err
	}
	w := newWaiting(options.budget)
	holder, err := resolveCredentialHolder(machine, source, command, w)
	if err != nil {
		w.stop()
		return nil, nil, err
	}
	return holder, w, nil
}

func resolveCredentialHolder(machine *client.Machine, source endpointSource, command string, w *waiting) (*cwire.HolderClient, error) {
	call, done := w.call()
	holder, err := machine.ResolveCredentialsHolder(call, client.Requirements{})
	done()
	if err != nil {
		return nil, notResolved(command, source, err)
	}
	return holder, nil
}

// managerContract is the credential manager the CLI's add and rotate call:
// its Store and Rotate wait for the person to answer the OS unlock prompt of a
// locked store (CONTRACT.md CRED-B4).
const managerContract = "abstraction.credentials/manager@1"

// maxUnlockWait is the longest wait_ms manager@1 takes.
const maxUnlockWait = 120 * time.Second

// The manager transport outlives one call's wait for the unlock prompt.
func credentialManagerTransport(binding client.Binding) listen.FrameClient {
	transport := binding.Transport()
	transport.Timeout = maxUnlockWait + 10*time.Second
	return transport
}

type credentialInstallation struct {
	selectRuntime func(context.Context) (bootstrap.Selection, error)
	activate      func(context.Context, bootstrap.Selection) error
}

type credentialWriteRuntime struct {
	machine  *client.Machine
	source   endpointSource
	selected bootstrap.Selection
	activate func(context.Context, bootstrap.Selection) error
}

func (i credentialInstallation) bind(ctx context.Context, options serviceOptions, diagnostics io.Writer, command string) (credentialWriteRuntime, error) {
	endpoint, source := resolveEndpoint(options.endpoint)
	if source != endpointInstalled {
		// Freeze the endpoint even if it originally came from the environment.
		options.endpoint = endpoint
		machine, _, err := options.verifiedMachine(diagnostics, command, credentialsUsage)
		return credentialWriteRuntime{machine: machine, source: source}, err
	}
	if options.runtimeProgram != "" {
		return credentialWriteRuntime{}, flagMistake(diagnostics, command, credentialsUsage, "--runtime-program verifies an --endpoint; give both")
	}
	selected, err := i.selectRuntime(ctx)
	if err != nil {
		return credentialWriteRuntime{}, notResolved(command, source, err)
	}
	if selected.EndpointFromEnvironment {
		return credentialWriteRuntime{}, flagMistake(diagnostics, command, credentialsUsage, "a named endpoint requires --runtime-program")
	}
	return credentialWriteRuntime{machine: client.NewVerified(selected.Endpoint, selected.Server), source: source,
		selected: selected, activate: i.activate}, nil
}

func (r credentialWriteRuntime) binding(w *waiting, contract string) (client.Binding, error) {
	call, done := w.call()
	defer done()
	return r.resolveBinding(call, contract)
}

var errCredentialResolutionDeadline = errors.New("credential resolution deadline reached")

func (r credentialWriteRuntime) resolveBinding(call context.Context, contract string) (client.Binding, error) {
	if err := call.Err(); err != nil {
		return client.Binding{}, err
	}
	// The resolver's minimum allowance can outlive an ordinary deadline.
	// Use the original deadline as a hard cutoff before acquiring a secret.
	deadline, _ := call.Deadline()
	strict, cancel := context.WithDeadlineCause(context.WithoutCancel(call), deadline, errCredentialResolutionDeadline)
	defer cancel()
	stop := context.AfterFunc(call, cancel)
	defer stop()
	binding, err := r.machine.ResolveService(strict, contract, client.Requirements{})
	if expired := call.Err(); expired != nil {
		return client.Binding{}, expired
	}
	if expired := strict.Err(); expired != nil {
		return client.Binding{}, expired
	}
	return binding, err
}

// Only the first resolution can activate an absent selected installation.
// Every retry and later operation keeps that selection's server expectation.
func (r credentialWriteRuntime) firstBinding(w *waiting, contract string) (client.Binding, error) {
	call, done := w.call()
	defer done()
	binding, err := r.resolveBinding(call, contract)
	if expired := call.Err(); expired != nil {
		return client.Binding{}, expired
	}
	var unavailable *client.ResolutionError
	if r.activate == nil || (runtime.GOOS != "windows" && runtime.GOOS != "linux") ||
		!errors.As(err, &unavailable) || unavailable.Status != client.RuntimeUnavailable ||
		!errors.Is(err, fs.ErrNotExist) || errors.Is(err, listen.ErrServerUntrusted) {
		return binding, err
	}
	activationErr := r.activate(call, r.selected)
	if expired := call.Err(); expired != nil {
		return client.Binding{}, expired
	}
	if activationErr != nil {
		if errors.Is(activationErr, bootstrap.ErrUpgradeInProgress) {
			return client.Binding{}, &client.ResolutionError{Status: client.UpgradeInProgress,
				Capability: "abstraction.credentials", Contract: contract, LookedFor: "the installed runtime at " + r.selected.Endpoint, Err: activationErr}
		}
		return client.Binding{}, errors.Join(err, activationErr)
	}
	return r.resolveBinding(call, contract)
}

func (r credentialWriteRuntime) storeRoute(command string, w *waiting) (listen.FrameClient, *cwire.HolderClient, error) {
	manager, err := r.firstBinding(w, managerContract)
	if err == nil {
		return credentialManagerTransport(manager), nil, nil
	}
	if !olderCredentialManager(err) {
		return listen.FrameClient{}, nil, notResolved(command, r.source, err)
	}
	holder, err := r.binding(w, client.CredentialsHolderContract)
	if err != nil {
		return listen.FrameClient{}, nil, notResolved(command, r.source, err)
	}
	return listen.FrameClient{}, cwire.NewHolderClient(holder.Transport()), nil
}

// Only an authenticated resolver's incompatible result can select holder@1.
// A transport, server verification, authority or readiness error ends the call.
func olderCredentialManager(err error) bool {
	var result *client.ResolutionError
	if !errors.As(err, &result) {
		return false
	}
	status, known := result.Refusal()
	return known && status == client.ResolutionStatusIncompatible
}

// unlockCall bounds a Store or Rotate that may wait for the person to answer
// the OS unlock prompt: up to two minutes inside the command's --timeout. It
// returns the call's context, its end and the wait_ms the call passes, which
// leaves the runtime five seconds of the call for its answer.
func (w *waiting) unlockCall() (context.Context, func(), int64) {
	const reply = 5 * time.Second
	budget := maxUnlockWait + reply
	if deadline, ok := w.ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline))
	}
	wait := min(max(budget-reply, 0), maxUnlockWait)
	ctx, cancel := context.WithTimeout(w.ctx, max(budget, time.Millisecond))
	return ctx, cancel, wait.Milliseconds()
}

// credentialWrite is the answer of an add or rotate from manager@1, or from
// holder@1 on a runtime that predates manager@1.
type credentialWrite struct {
	outcome, revision, reason string
	current                   any
}

// storeReason says why an add or rotate found the credential store
// unavailable, from the reply's availability members.
func storeReason(cause *cwire.AvailabilityCause, prompt bool, retryAfterMs *int64) string {
	if cause == nil || *cause != cwire.AvailabilityCauseLocked {
		return ""
	}
	switch {
	case prompt:
		return "the credential store is locked; answer the system's unlock prompt, then run the command again"
	case retryAfterMs != nil:
		return fmt.Sprintf("the credential store is locked; run the command again in %d seconds to see the unlock prompt", (*retryAfterMs+999)/1000)
	}
	return "the credential store is locked; unlock it and run the command again"
}

func listCredentials(w *waiting, holder *cwire.HolderClient, command string) ([]cwire.Metadata, cwire.Limits, error) {
	var records []cwire.Metadata
	var limits cwire.Limits
	cursor := ""
	for {
		call, done := w.call()
		page, err := holder.WithContext(call).List(cursor, 64)
		done()
		if err != nil {
			return nil, limits, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		if page.Outcome != cwire.PageOutcomePage {
			return nil, limits, refusal(command, page.Outcome.String(), "")
		}
		records, limits = append(records, page.Records...), page.Limits
		if page.Complete {
			return records, limits, nil
		}
		cursor = page.Next
	}
}

func findCredential(w *waiting, holder *cwire.HolderClient, command, name string) (cwire.Metadata, error) {
	records, _, err := listCredentials(w, holder, command)
	if err != nil {
		return cwire.Metadata{}, err
	}
	for _, r := range records {
		if r.Name == name && r.State != cwire.StateRevoked {
			return r, nil
		}
	}
	return cwire.Metadata{}, refusal(command, "unknown", name)
}

func absolutePrograms(diagnostics io.Writer, command, usage string, paths []string) ([]string, error) {
	var programs []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			return nil, flagMistake(diagnostics, command, usage, fmt.Sprintf("program %q must be an absolute executable path", p))
		}
		programs = append(programs, filepath.Clean(p))
	}
	return programs, nil
}

// setApplyRule records the exact abstraction.credentials/apply rule for program
// on credential:<name> through the runtime's rights operator service.
func setApplyRule(options serviceOptions, w *waiting, diagnostics io.Writer, command, name, program string, permit bool) error {
	account, err := user.Current()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: account unavailable: %w", command, err)}
	}
	machine, source, err := options.machine(diagnostics, command, credentialsUsage)
	if err != nil {
		return err
	}
	return setApplyRuleOn(machine, source, w, command, account.Uid, name, program, permit)
}

func setApplyRuleOn(machine *client.Machine, source endpointSource, w *waiting, command, account, name, program string, permit bool) error {
	call, done := w.call()
	operator, err := whileNotReady(call, func(ctx context.Context) (*rights.Operator, error) {
		return machine.ResolveRightsOperator(ctx, client.Requirements{})
	})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: account, Program: program}, Action: credentials.ActionApply, Resource: credentials.ResourceFor(name), Permit: permit}
	// A rights change from the command line is a request the person confirms
	// in a popup (rights RIGHTS-O17); it waits as long as a rights grant does.
	state, err := requestChange(operator, rightswire.PolicyChange{Kind: rightswire.ChangeKindSetRule, Rule: &rule}, untilSettled, timeoutOf(func() (context.Context, context.CancelFunc) {
		ctx, cancel := w.call()
		return ctx, context.CancelFunc(cancel)
	}))
	if err != nil {
		return changeUncertain(command, err)
	}
	return changeFailure(command, state)
}

// whileNotReady resolves a service of the runtime and asks again while the
// runtime answers not_ready, until ctx ends. The runtime reads its decision
// state again by itself, so a command that has already stored a credential
// waits for that instead of ending half done. When ctx ends first, the last
// not_ready answer is returned.
func whileNotReady[T any](ctx context.Context, resolve func(context.Context) (T, error)) (T, error) {
	const first, last = 50 * time.Millisecond, time.Second
	for wait := first; ; wait = min(2*wait, last) {
		service, err := resolve(ctx)
		var refused *client.ResolutionError
		if !errors.As(err, &refused) {
			return service, err
		}
		if status, known := refused.Refusal(); !known || status != client.ResolutionStatusNotReady {
			return service, err
		}
		again := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			again.Stop()
			return service, err
		case <-again.C:
		}
	}
}

// credentialsBackendGOOS is the platform credentialsBackend judges; tests set it.
var credentialsBackendGOOS = runtime.GOOS

func credentialsBackend(output, diagnostics io.Writer, choice, state string) error {
	const command = "credentials backend"
	// Only a Linux runtime reads this choice. Elsewhere, writing it would also
	// create the credentials directory, and a Windows state with that directory
	// and no store marker binds to the Credential Manager (CRED-B1).
	if credentialsBackendGOOS != "linux" {
		return flagMistake(diagnostics, command, credentialsUsage, "only a Linux runtime reads a store choice; this one selects its store itself")
	}
	if choice != credentials.StoreFile && choice != "file" && choice != credentials.StoreSecretService {
		return flagMistake(diagnostics, command, credentialsUsage, "choose file or secret-service")
	}
	guardState := state
	if state == "" {
		// The default state is the account's; a view private to a package must not write it.
		if err := oasetup.RefuseVirtualizedProfile(command, bootstrap.CurrentProfileView); err != nil {
			return err
		}
		var err error
		if state, err = managedJobRoot(""); err != nil {
			return err
		}
		state = filepath.Dir(state)
	}
	if !filepath.IsAbs(state) {
		return flagMistake(diagnostics, command, credentialsUsage, "--state-dir must be absolute")
	}
	releaseSettings, err := selectedStateGuard(context.Background(), guardState)
	if err != nil {
		return err
	}
	defer releaseSettings()
	if choice == "file" {
		choice = credentials.StoreFile
	}
	if err := credentials.WriteLinuxStoreChoice(filepath.Join(state, "credentials"), choice); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "credentials store for %s: %s (restart the runtime to apply)\n", state, choice)
	return err
}

func credentialReport(output io.Writer, asJSON bool, value any, text string) error {
	if asJSON {
		return writeJSON(output, value)
	}
	_, err := fmt.Fprintln(output, text)
	return err
}

// waitsForYou says that a change waits for the person's answer to the
// question the refusal names, or "" when it names none.
func waitsForYou(detail *rightswire.RefusalDetail) string {
	if detail == nil || detail.Question == "" || detail.Decision != rightswire.RefusalDecisionPersonOnly {
		return ""
	}
	return "answer the question on this PC's screen, then run the same command again (question " + detail.Question + ")"
}
