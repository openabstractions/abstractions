package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

const providerUsage = `Usage: openabstractions provider <command>

Reads and writes the runtime's directory of the programs it knows, in three roles.

  provider  serves OA contracts on an OA endpoint. The runtime launches an
            on-demand one when a resolution first needs it, restarts it with
            backoff, and offers its contracts to applications after the
            runtime's own services while the process at its endpoint runs the
            declared program and endpoint@1 Describe lists every declared
            contract ready.
  host      a foreign HTTP engine the router reaches at a base URL, with its
            wire kind, credential, profiles and ceiling. Add and remove one
            with "openabstractions inference server", which writes the same
            declaration.
  remote    another runtime over mutual TLS, whose hosts are listed as
            NAME/HOST.

A declaration is declared by the operator program that wrote it, by the
product whose own record names its address, or by the installation, which
ships declaration files in the directory "declarations" beside the installed
openabstractions executable. A shipped declaration may name its program as a
bare file name with no path separator; the runtime resolves it against the
tools directory "declarations" sits beside, the directory holding the
runtime's own operator programs, and that resolved absolute path is what it
launches and names to its rights rules. A bare name resolving to no file is
reported invalid, naming the shipped name and the resolved path. A
declaration added with "provider add" always names its program by an
absolute path. Withdrawing a declaration of a product or the installation
disables it by name, so a reinstall does not bring it back; declaring that
name again enables it.

Commands:
  provider list          every declaration, its role, readiness, described
                         contracts and accepted resources
  provider add -         read one typed RegistrationSpec from standard input
                         (at most 262144 bytes); create or conditionally replace
                         the same native program's registration
  provider add <name> --program PATH --provider-endpoint NAME --contract CONTRACT
                         [--arg ARG]... [--activate on-demand|attach]
                         [--guarantee NAME]... [--model NAME]... [--profiles LIST]
                         [--supported-extension PROFILE:OWNER/NAME]... [--store NAME]...
                         [--card N]...
                         declare a provider at the listed revision
  provider add <name> --remote HOST:PORT --server-name NAME --trust FILE
                         --client FILE --client-key FILE --server-key-sha256 HEX [--credential NAME]
                         [--profiles LIST] [--supported-extension PROFILE:OWNER/NAME]...
                         declare another runtime at the listed revision
  provider remove <name> withdraw a declaration; an on-demand child ends. A
                         declaration of a product or the installation is
                         disabled by name instead of removed

provider add:
  --program PATH       the absolute executable path the runtime launches and
                       requires of the process serving the endpoint; a program
                       cannot declare itself. Stored and compared as the
                       canonical long path: a short DOS 8.3 launch alias
                       names the same program as its long spelling
  --provider-endpoint NAME
                       the local endpoint name the provider listens on
                       (a-z, 0-9, _ . -)
  --contract CONTRACT  a contract it serves, repeatable: any generated service's
                       wire name, such as abstraction.inference/chat@1 or
                       abstraction.storage/inventory-source@1
  --arg ARG            one program argument, repeatable, in order; {endpoint}
                       is replaced by the endpoint name
  --activate MODE      on-demand (default) launches the program when needed;
                       attach reads a provider something else started
  --guarantee NAME     a guarantee its candidates advertise, repeatable
  --model NAME         a model a native inference provider serves, repeatable;
                       kept as its explicit mediation allowlist. PROFILE:NAME,
                       with PROFILE one of --profiles, serves NAME for that
                       profile only; a bare NAME serves every listed profile
  --profiles LIST      comma-separated profiles it serves, kept as resources
                       profile:NAME
  --supported-extension PROFILE:OWNER/NAME
                       a required extension key this provider or remote runtime
                       can examine for a declared inference profile; repeatable;
                       requires registry@2 on the selected runtime
  --store NAME         for an inventory source, a store the runtime accepts
                       from it, repeatable and required; kept as the resource
                       store:NAME, and writes the rule
                       abstraction.storage/inventory.provide on store:NAME for
                       the program
  --card N             a GPU card the provider loads its engine's work onto,
                       repeatable (0 is the first); kept as the resource
                       card:N, and writes the rules abstraction.resource/hold
                       on card:N and on awake for the program, since a card
                       holder runs GPU work and holds the wake lease while it
                       does (resource CONTRACT.md RES-A1, RES-G5)
  --remote HOST:PORT   declares another runtime (oa-remote@1) reached over mutual
                       TLS; it serves abstraction.inference/chat@1 and
                       abstraction.router/router@1, and the runtime's operator
                       programs receive abstraction.inference/complete on
                       host:NAME
  --server-name NAME   the name the remote runtime's certificate carries
  --server-key-sha256 HEX  SHA-256 of the remote leaf SPKI, 64 lowercase hex digits
  --trust FILE         PEM roots trusted for the remote runtime
  --client FILE        this runtime's PEM client certificate
  --client-key FILE    this runtime's PEM client private key
  --credential NAME    the credential the remote runtime holds and applies

Every command accepts --endpoint, --timeout and --json. The endpoint is
--endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the
installed runtime. Declaring needs abstraction.facade/provider.manage, which
the command line and the Panel hold by installation.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.

Exit codes: 0 done, 1 not now (runtime not resolved, transport failure or
unavailable), 2 misuse, 3 refused (forbidden, conflict, invalid), 4 unknown.
`

func providerCommand(args []string, output, diagnostics io.Writer) error {
	return providerCommandInput(args, os.Stdin, output, diagnostics)
}

func providerCommandInput(args []string, input io.Reader, output, diagnostics io.Writer) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, providerUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "provider: a command is required", "openabstractions provider --help")
	}
	command := "provider " + args[0]
	switch args[0] {
	case "list", "add", "remove":
	default:
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("provider: no command called %q", args[0]), "openabstractions provider --help")
	}
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, providerUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	program := flags.String("program", "", "program path")
	endpoint := flags.String("provider-endpoint", "", "provider endpoint name")
	activate := flags.String("activate", "on-demand", "on-demand or attach")
	profiles := flags.String("profiles", "", "comma-separated profiles")
	remoteAt := flags.String("remote", "", "remote runtime host:port")
	serverName := flags.String("server-name", "", "remote runtime certificate name")
	trustRoots := flags.String("trust", "", "PEM roots trusted for the remote runtime")
	clientCert := flags.String("client", "", "PEM client certificate")
	clientKey := flags.String("client-key", "", "PEM client private key")
	serverKeySHA256 := flags.String("server-key-sha256", "", "64 lowercase hex digits of the remote server leaf SPKI SHA-256")
	credential := flags.String("credential", "", "credential the remote runtime applies")
	var contracts, arguments, guarantees, models, stores, extensions, cards repeated
	flags.Var(&contracts, "contract", "contract served")
	flags.Var(&arguments, "arg", "program argument")
	flags.Var(&guarantees, "guarantee", "advertised guarantee")
	flags.Var(&models, "model", "served inference model")
	flags.Var(&extensions, "supported-extension", "profile and supported extension key")
	flags.Var(&stores, "store", "accepted inventory store")
	flags.Var(&cards, "card", "GPU card the provider loads work onto")
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, providerUsage, args[1:], err)
	}
	wantsName := command != "provider list"
	if wantsName != (len(positional) == 1) || len(positional) > 1 {
		if wantsName {
			return flagMistake(diagnostics, command, providerUsage, "name exactly one provider")
		}
		return flagMistake(diagnostics, command, providerUsage, "takes no arguments")
	}
	activation := wire.ActivationOnDemand
	var spec *registration.RegistrationSpec
	if command == "provider add" && positional[0] == "-" {
		if *program != "" || *endpoint != "" || *remoteAt != "" || *profiles != "" || *serverName != "" || *trustRoots != "" || *clientCert != "" || *clientKey != "" || *serverKeySHA256 != "" || *credential != "" || *activate != "on-demand" ||
			len(contracts)+len(arguments)+len(guarantees)+len(models)+len(stores)+len(extensions)+len(cards) != 0 {
			return flagMistake(diagnostics, command, providerUsage, "typed standard input takes no declaration flags")
		}
		spec, err = readProviderRegistration(input)
		if err != nil {
			return flagMistake(diagnostics, command, providerUsage, err.Error())
		}
	}
	if command == "provider add" && spec == nil {
		if *remoteAt == "" && *serverKeySHA256 != "" {
			return flagMistake(diagnostics, command, providerUsage, "--server-key-sha256 requires --remote")
		}
		switch {
		case *remoteAt != "":
			if *program != "" || *endpoint != "" || len(contracts) > 0 || len(arguments) > 0 || len(models) > 0 || len(stores) > 0 || len(cards) > 0 {
				return flagMistake(diagnostics, command, providerUsage, "--remote takes no --program, --provider-endpoint, --contract, --arg, --store or --card")
			}
			activation = wire.ActivationRemote
		case *activate == "on-demand":
		case *activate == "attach":
			activation = wire.ActivationAttach
		default:
			return flagMistake(diagnostics, command, providerUsage, "--activate is on-demand or attach")
		}
		if *remoteAt == "" && (*program == "" || !filepath.IsAbs(*program) || *endpoint == "" || len(contracts) == 0) {
			return flagMistake(diagnostics, command, providerUsage, "--program (absolute), --provider-endpoint and --contract are required")
		}
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, providerUsage, "--timeout must not be negative")
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, providerUsage)
	if err != nil {
		return err
	}
	if spec != nil {
		call, done := w.call()
		registry, resolveErr := machine.ResolveRegistryV3(call, client.Requirements{})
		done()
		if resolveErr != nil {
			return notResolved(command, source, resolveErr)
		}
		held, holdErr := holdRegistrationProgram(w.ctx, *spec)
		if holdErr != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, holdErr)}
		}
		if held != nil {
			defer held.Close()
		}
		prepareProviderFacets(w.ctx, spec)
		var undoLend func(context.Context) error
		if readsContent(*spec) {
			call, done = w.call()
			var lendErr error
			undoLend, lendErr = residencyLendsFirst(call, machine, spec.Program)
			done()
			if lendErr != nil {
				fmt.Fprintf(diagnostics, "%s: model residency keeps its borrowers: %v\n", command, lendErr)
			}
		}
		unlend := func() {
			if undoLend == nil {
				return
			}
			call, done := w.call()
			defer done()
			if err := undoLend(call); err != nil {
				fmt.Fprintf(diagnostics, "%s: model residency keeps the new borrower: %v\n", command, err)
			}
		}
		if held != nil {
			if err := held.Recheck(w.ctx); err != nil {
				unlend()
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: the registered program changed before its registration: %w", command, err)}
			}
		}
		call, done = w.call()
		change, registerErr := writeProviderRegistration(call, registryV3Editor{registry}, *spec)
		done()
		if registerErr != nil {
			unlend()
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, registerErr)}
		}
		if change.Outcome != registration.OutcomeApplied {
			unlend()
			return refusal(command, change.Outcome.String(), change.Reason)
		}
		return credentialReport(output, options.asJSON, change, fmt.Sprintf("registered; revision %s", change.Revision))
	}
	call, done := w.call()
	useV2 := command == "provider add" && (len(extensions) > 0 || *remoteAt != "")
	var registry *wire.RegistryClient
	var registryV2 *wire.RegistryV2Client
	if useV2 {
		registryV2, err = machine.ResolveRegistryV2(call, client.Requirements{})
	} else {
		registry, err = machine.ResolveRegistry(call, client.Requirements{})
	}
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	transport := func(err error) error {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	call, done = w.call()
	var list wire.DeclarationList
	if useV2 {
		page, pageErr := registryV2.WithContext(call).DeclarationsPinned()
		list.Outcome, list.Revision, err = page.Outcome, page.Revision, pageErr
	} else {
		list, err = registry.WithContext(call).Declarations()
	}
	done()
	if err != nil {
		return transport(err)
	}
	if list.Outcome != wire.DeclarationListOutcomePage {
		return refusal(command, list.Outcome.String(), "")
	}
	if command == "provider list" {
		if options.asJSON {
			return writeJSON(output, list)
		}
		return printDeclarations(output, list)
	}
	name := positional[0]
	call, done = w.call()
	var change wire.DeclarationChange
	if command == "provider add" {
		declaration := wire.Declaration{Name: name, Program: *program, Arguments: append([]string{}, arguments...), Endpoint: *endpoint,
			Transport: wire.DeclarationTransportNative, Contracts: contracts, Guarantees: guarantees, Activation: activation}
		var supported []wire.DeclarationExtension
		if *program != "" {
			declaration.Program = identity.CanonicalProgramPath(filepath.Clean(*program))
		}
		for _, profile := range splitList(*profiles) {
			declaration.Resources = append(declaration.Resources, "profile:"+profile)
		}
		declaration.Models = append([]string{}, models...)
		for _, item := range extensions {
			profile, key, ok := strings.Cut(item, ":")
			if !ok || profile == "" || key == "" {
				return flagMistake(diagnostics, command, providerUsage, "--supported-extension is PROFILE:OWNER/NAME")
			}
			supported = append(supported, wire.DeclarationExtension{Profile: profile, Key: key})
		}
		for _, store := range stores {
			declaration.Resources = append(declaration.Resources, ResourceStore(store))
		}
		for _, card := range cards {
			if n, convErr := strconv.Atoi(card); convErr != nil || n < 0 || strconv.Itoa(n) != card {
				return flagMistake(diagnostics, command, providerUsage, "--card is a card number: 0, 1, ...")
			}
			declaration.Resources = append(declaration.Resources, ResourceCard(card))
		}
		if *remoteAt != "" {
			declaration.Transport, declaration.Endpoint, declaration.Contracts = wire.DeclarationTransportRemote, "tls://"+*remoteAt, append([]string{}, remoteContracts...)
			declaration.Remote = &wire.RemoteTrust{ServerName: *serverName, Roots: absolute(*trustRoots), Certificate: absolute(*clientCert), Key: absolute(*clientKey), Credential: *credential}
		}
		declare := func(revision string) (wire.DeclarationChange, error) {
			if useV2 {
				return registryV2.WithContext(call).DeclarePinned(revision, wire.PinnedDeclaration{Declaration: declaration, SupportedExtensions: supported, RemoteServerKeySHA256: *serverKeySHA256})
			}
			return registry.WithContext(call).Declare(revision, declaration)
		}
		read := func() (wire.DeclarationList, error) {
			if !useV2 {
				return registry.WithContext(call).Declarations()
			}
			page, err := registryV2.WithContext(call).DeclarationsPinned()
			next := wire.DeclarationList{Outcome: page.Outcome, Revision: page.Revision}
			for _, d := range page.Declarations {
				next.Declarations = append(next.Declarations, d.State)
			}
			return next, err
		}
		change, err = declareWhileNameFree(call, list, name, declare, read)
	} else {
		change, err = withdrawWhileRowHolds(call, registry, list, name)
	}
	done()
	if err != nil {
		return transport(err)
	}
	if change.Outcome != wire.DeclarationEditOutcomeApplied {
		// A declaration from the command line is a request the person
		// confirms (architect ruling (3) of 2026-11-22).
		if handled, err := followPendingEdit(w.ctx, machine, command, change.Reason); handled {
			if err == nil {
				return credentialReport(output, options.asJSON, change, fmt.Sprintf("%s %s; allowed", strings.TrimPrefix(command, "provider "), name))
			}
			return err
		}
		return refusal(command, change.Outcome.String(), change.Reason)
	}
	return credentialReport(output, options.asJSON, change, fmt.Sprintf("%s %s; revision %s", strings.TrimPrefix(command, "provider "), name, change.Revision))
}

// withdrawWhileRowHolds withdraws name at the listed revision. When another
// writer saved meanwhile and the named declaration still reads as listed, the
// person's turn-off repeats at the new revision; a changed one returns the
// conflict.
func withdrawWhileRowHolds(ctx context.Context, registry *wire.RegistryClient, list wire.DeclarationList, name string) (wire.DeclarationChange, error) {
	row := func(list wire.DeclarationList) (wire.Declaration, string, bool) {
		i := slices.IndexFunc(list.Declarations, func(d wire.DeclarationState) bool { return d.Declaration.Name == name })
		if i < 0 {
			return wire.Declaration{}, "", false
		}
		return list.Declarations[i].Declaration, list.Declarations[i].DeclaredBy, true
	}
	pause := time.Millisecond
	for {
		change, err := registry.WithContext(ctx).Withdraw(list.Revision, name)
		if err != nil || change.Outcome != wire.DeclarationEditOutcomeConflict || change.Reason != "revision" {
			return change, err
		}
		select {
		case <-ctx.Done():
			change.Reason = "the list kept changing; try again"
			return change, nil
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Second)
		before, by, had := row(list)
		next, err := registry.WithContext(ctx).Declarations()
		if err != nil {
			return change, err
		}
		if next.Outcome != wire.DeclarationListOutcomePage {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Revision: change.Revision, Reason: next.Outcome.String()}, nil
		}
		after, nextBy, has := row(next)
		if had != has || by != nextBy || !reflect.DeepEqual(before, after) {
			change.Reason = "changed"
			return change, nil
		}
		list = next
	}
}

func readProviderRegistration(input io.Reader) (*registration.RegistrationSpec, error) {
	const limit = 262144
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("registration input exceeds %d bytes", limit)
	}
	return registration.DecodeRegistrationSpec(raw)
}

type providerRegistrationEditor interface {
	Registrations(context.Context, string, int64) (registration.Page, error)
	Register(context.Context, registration.RegistrationSpec) (registration.Change, error)
	Replace(context.Context, string, registration.RegistrationSpec) (registration.Change, error)
}

// writeProviderRegistration refreshes a native program at the revision just
// read. The receiving registry revalidates identity, source and the whole spec.
func writeProviderRegistration(ctx context.Context, registry providerRegistrationEditor, spec registration.RegistrationSpec) (registration.Change, error) {
	if len(spec.Providers)+len(spec.Servers)+len(spec.Remotes)+len(spec.Applications) == 0 {
		return registration.Change{Outcome: registration.OutcomeInvalid, Reason: "registration:invalid:facets"}, nil
	}
	if spec.Program != "" {
		cursor := ""
		var matched *registration.Registration
		for {
			page, err := registry.Registrations(ctx, cursor, 64)
			if err != nil {
				return registration.Change{}, err
			}
			if page.Outcome != registration.OutcomePage {
				return registration.Change{Outcome: page.Outcome, Reason: page.Reason, Refusal: page.Refusal}, nil
			}
			for _, current := range page.Registrations {
				if current.Spec.Program != "" && oasetup.SamePrograms(current.Spec.Program, spec.Program) {
					if matched != nil {
						return registration.Change{Outcome: registration.OutcomeInvalid, Reason: "registration:ambiguous:program"}, nil
					}
					copy := current
					matched = &copy
				}
			}
			if page.Cursor == "" {
				break
			}
			if page.Cursor == cursor {
				return registration.Change{}, errors.New("registry continuation did not advance")
			}
			cursor = page.Cursor
		}
		if matched != nil {
			keepEarlierRecipes(matched.Spec.Providers, spec.Providers)
			spec.Providers = mergeProviderFacets(matched.Spec.Providers, spec.Providers, func(v registration.ProviderFacet) string { return v.Name })
			spec.Servers = mergeProviderFacets(matched.Spec.Servers, spec.Servers, func(v registration.ServerFacet) string { return v.Name })
			spec.Remotes = mergeProviderFacets(matched.Spec.Remotes, spec.Remotes, func(v registration.RemoteFacet) string { return v.Name })
			spec.Applications = mergeProviderFacets(matched.Spec.Applications, spec.Applications, func(v registration.ApplicationFacet) string { return v.Name })
			return registry.Replace(ctx, matched.Revision, spec)
		}
	}
	return registry.Register(ctx, spec)
}

// Upsert names within their typed kind. Omission preserves the existing facet;
// explicit Remove owns deletion. Duplicate submitted names reach the registry's
// whole-spec validator together.
func mergeProviderFacets[T any](current, submitted []T, name func(T) string) []T {
	names := make(map[string]bool, len(submitted))
	for _, facet := range submitted {
		names[name(facet)] = true
	}
	merged := make([]T, 0, len(current)+len(submitted))
	for _, facet := range current {
		if !names[name(facet)] {
			merged = append(merged, facet)
		}
	}
	return append(merged, submitted...)
}

// printDeclarations writes the registry listing as a table.
// declareWhileNameFree declares at the list's revision. A revision conflict
// reads the list again and declares at its new revision while no row holds
// the name, within ctx: another edit moved the list, and an add of a free
// name does not depend on it.
func declareWhileNameFree(ctx context.Context, list wire.DeclarationList, name string, declare func(string) (wire.DeclarationChange, error), read func() (wire.DeclarationList, error)) (wire.DeclarationChange, error) {
	for {
		change, err := declare(list.Revision)
		if err != nil || change.Outcome != wire.DeclarationEditOutcomeConflict || change.Reason != "revision" || ctx.Err() != nil {
			return change, err
		}
		next, err := read()
		if err != nil {
			return change, err
		}
		if next.Outcome != wire.DeclarationListOutcomePage {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Revision: change.Revision, Reason: next.Outcome.String()}, nil
		}
		if slices.ContainsFunc(next.Declarations, func(d wire.DeclarationState) bool { return d.Declaration.Name == name }) {
			return change, nil
		}
		list = next
	}
}

func printDeclarations(output io.Writer, list wire.DeclarationList) error {
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "NAME\tROLE\tACTIVATION\tCONTRACTS\tMODELS\tENDPOINT\tPROGRAM\tREADINESS\tDESCRIBED\tRESTARTS\tRESOURCES\tACCEPTED\tDECLARED BY\tDECLARED")
	for _, p := range list.Declarations {
		d := p.Declaration
		readiness := p.Readiness.String()
		if p.Why != "" {
			readiness += ": " + p.Why
		}
		var described []string
		for _, s := range p.Described {
			described = append(described, s.Contract+"="+s.Readiness.String())
		}
		// A host declares no OA endpoint or program: its engine stands there.
		endpoint, program := d.Endpoint, d.Program
		if h := d.Host; h != nil {
			endpoint, program = h.Base, h.Kind
			if h.Credential != "" {
				program += " " + h.Credential
			}
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", d.Name, p.Role, d.Activation, strings.Join(d.Contracts, ","), strings.Join(d.Models, ","), endpoint, program,
			readiness, strings.Join(described, ","), p.Restarts, strings.Join(d.Resources, ","), strings.Join(p.Accepted, ","), p.DeclaredBy,
			time.UnixMilli(p.DeclaredUnixMs).UTC().Format(time.RFC3339))
	}
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintf(table, "revision: %s\n", list.Revision)
	return table.Flush()
}
