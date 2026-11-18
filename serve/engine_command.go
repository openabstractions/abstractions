package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

const engineUsage = `Usage: openabstractions engine check <package> [options]
       openabstractions engine install <name> [--archive <zip>] [options]

Tools for engine packages (provider kit KIT-PK1).

  check <package>   runs the engine conformance profile against a runtime
                    of its own
  install <name>    installs the engine Catalog's package <name> from its
                    archive and declares it on the runtime

install has the runtime's Download service fetch the archive the Catalog pins,
or takes it from --archive. It admits the archive only when it is the one
OA's engine Catalog names by size and SHA-256, its oa-engine.json the Catalog's by SHA-256, and this
platform's build files the manifest's. The package goes into OA's engine
folder, engines/packages/<name>/<version>, and the runtime serves it as the
provider engine-<name> through the modelhostd beside this command, over OA
IPC: the engine opens no port. --part ROLE=PATH and --option NAME=VALUE give
the model's parts and preset, as for check; --version picks a Catalog
version.

<package> is a packed engine package folder: oa-engine.json and one folder per
build, os-arch-backend. check starts its own isolated runtime from this
command's program, in a scratch folder under this account's temporary folder,
and is its operator. It declares the package there as the provider
engine-check-<name>, which that runtime starts as "modelhostd serve-package"
with the modelhostd beside this command. The package's name is the model it
serves, for each profile its contracts give (chat@3 is chat, speech@1 is
speech). Your own runtime never sees the package or any rule check writes: a
package served from a folder runs only on check's runtime.

check prints one line per case: PASS, FAIL or INCOMPLETE, the case, its rules
and the reason. A case check did not reach is INCOMPLETE and never passes.

  manifest     oa-engine.json decodes with the generated reader and binds oa-ipc
  install      the runtime starts modelhostd for the package, which installs
               and proves the build before it serves
  listing      the runtime's model listing (router@1 Models) lists the
               package's model for each profile; the signed Catalog comes later
  <contract>   each contract in serves, called through the runtime's inference
               service over OA IPC, the path the HTTP gateway takes
  yield        the engine leases its resource while loaded, yields it when
               another holder asks for it, and loads again on the next call
  exit record  modelhost's "engine exit" record, read through the runtime's logs
  sockets      the engine's process tree holds no TCP or UDP socket
  loans        KIT-MB7's receiver cases for each part that declares loans
  share        with --share, the engine-control demo on this machine: a
               second engine package, hosted by check under its own lease,
               asks for the card the first engine holds; the broker asks
               modelhostd to yield, and the second engine draws a picture

  --yield=false  skip the yield, which then reads INCOMPLETE. The yield is
                 on by default: it asks check's own runtime for all of this
                 machine's memory on the engine's resource, which asks every
                 program leasing it there, the engine alone, to give it back.
                 It unloads no model of your own runtime

check writes, in its own runtime, the rules a person's answers to the
first-use questions would write: abstraction.inference/complete on
host:engine-check-<name>, the write and read of output:speech for a speech
engine, abstraction.logging/history.read on modelhostd's records, and for the
yield abstraction.resource/hold on the engine's resource. That runtime
writes modelhostd's hold on the resource the package's device names. When
check ends, on an error or an interrupt too, it stops its runtime and removes
the scratch folder; the next check removes one a killed check left.

--part ROLE=PATH gives the model's part file for each part the package
declares, and --option NAME=VALUE fills the manifest's {option:NAME}; both
are repeatable and passed to modelhostd serve-package.

--share <package> runs the share case with a second engine package that
serves image@1; --share-part ROLE=PATH and --share-option NAME=VALUE give its
parts and preset. --evidence <folder> keeps the share case's records there:
before.json and after.json, the card's holders as the Panel's Device page
shows them, freed.json, the broker's resource.freed record, and the picture.
examples/engine_control_demo.py compares the three records.

check accepts --timeout and --json. --timeout bounds the whole check; the
default is 10 minutes.

Exit codes: 0 done (every case passed), 1 not now (check's own runtime did
not start), 2 misuse (or no package folder), 3 refused (a case failed), 5
failed (a case is incomplete).
`

// The results of one engine profile case.
const (
	enginePass       = "PASS"
	engineFail       = "FAIL"
	engineIncomplete = "INCOMPLETE"
)

// engineCase is one case of the engine profile and its result.
type engineCase struct {
	Case   string   `json:"case"`
	Rules  []string `json:"rules"`
	Result string   `json:"result"`
	Reason string   `json:"reason"`
}

// engineCheckOutput is what check prints with --json.
type engineCheckOutput struct {
	Package  string       `json:"package"`
	Engine   string       `json:"engine"`
	Provider string       `json:"provider"`
	Cases    []engineCase `json:"cases"`
}

func engineCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && isHelp(args[0]) {
		_, err := io.WriteString(output, engineUsage)
		return err
	}
	if len(args) == 0 {
		return commandMistake(diagnostics, "engine: a command is required", "openabstractions engine --help")
	}
	if args[0] == "install" {
		if containsHelp(args[1:]) {
			_, err := io.WriteString(output, engineUsage)
			return err
		}
		return engineInstall(args[1:], output, diagnostics)
	}
	if args[0] != "check" {
		return commandMistake(diagnostics, fmt.Sprintf("engine: no command called %q", args[0]), "openabstractions engine --help")
	}
	const command = "engine check"
	if containsHelp(args[1:]) {
		_, err := io.WriteString(output, engineUsage)
		return err
	}
	request, err := parseEngineCheck(command, args[1:], diagnostics)
	if err != nil {
		return err
	}
	check, err := newEngineCheck(request, diagnostics)
	if err != nil {
		return flagMistake(diagnostics, command, engineUsage, err.Error())
	}
	report, failure := check.run(command)
	return finishEngineCheck(command, report, output, request.options.asJSON, failure)
}

// engineCheckRequest is what check's command line asks for.
type engineCheckRequest struct {
	dir string
	// yield is on unless --yield=false (architect ruling 48a.3).
	yield bool
	// extra are the serve-package arguments for the package's model.
	extra   []string
	share   engineShare
	options serviceOptions
}

// parseEngineCheck reads check's options: the package folder, whether the
// yield runs, the budget and output form, the model's parts and options it
// passes to modelhostd serve-package, and the share case's package.
func parseEngineCheck(command string, args []string, diagnostics io.Writer) (engineCheckRequest, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var r engineCheckRequest
	flags.DurationVar(&r.options.budget, "timeout", 0, "deadline for the whole check")
	flags.BoolVar(&r.options.asJSON, "json", false, "emit one JSON document on stdout")
	flags.BoolVar(&r.yield, "yield", true, "ask the engine's resource back from every holder on check's own runtime")
	var parts, opts, shareParts, shareOpts repeated
	flags.Var(&parts, "part", "the model's part file, ROLE=PATH")
	flags.Var(&opts, "option", "a manifest option, NAME=VALUE")
	flags.StringVar(&r.share.dir, "share", "", "the share case's second engine package")
	flags.Var(&shareParts, "share-part", "the second package's part file, ROLE=PATH")
	flags.Var(&shareOpts, "share-option", "a second package's manifest option, NAME=VALUE")
	flags.StringVar(&r.share.evidence, "evidence", "", "the folder the share case keeps its records in")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return r, badFlag(flags, diagnostics, command, engineUsage, args, err)
	}
	mistake := func(text string) (engineCheckRequest, error) {
		return r, flagMistake(diagnostics, command, engineUsage, text)
	}
	if r.options.budget < 0 {
		return mistake("--timeout must not be negative")
	}
	if len(positional) != 1 {
		return mistake("name exactly one engine package folder")
	}
	r.dir = positional[0]
	partFiles := func(values repeated) (map[string]string, error) {
		out := map[string]string{}
		for _, v := range values {
			role, file, ok := strings.Cut(v, "=")
			abs, err := filepath.Abs(file)
			if !ok || role == "" || file == "" || err != nil {
				return nil, fmt.Errorf("%q is not ROLE=PATH", v)
			}
			out[role] = abs
		}
		return out, nil
	}
	optionValues := func(values repeated) (map[string]string, error) {
		out := map[string]string{}
		for _, v := range values {
			name, value, ok := strings.Cut(v, "=")
			if !ok || name == "" {
				return nil, fmt.Errorf("%q is not NAME=VALUE", v)
			}
			out[name] = value
		}
		return out, nil
	}
	files, err := partFiles(parts)
	if err != nil {
		return mistake("--part " + err.Error())
	}
	for _, role := range slices.Sorted(maps.Keys(files)) {
		r.extra = append(r.extra, "--part", role+"="+files[role])
	}
	values, err := optionValues(opts)
	if err != nil {
		return mistake("--option " + err.Error())
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		r.extra = append(r.extra, "--option", name+"="+values[name])
	}
	if r.share.parts, err = partFiles(shareParts); err != nil {
		return mistake("--share-part " + err.Error())
	}
	if r.share.options, err = optionValues(shareOpts); err != nil {
		return mistake("--share-option " + err.Error())
	}
	if r.share.dir == "" && (len(shareParts) > 0 || len(shareOpts) > 0 || r.share.evidence != "") {
		return mistake("--share-part, --share-option and --evidence need --share")
	}
	for _, folder := range []*string{&r.share.dir, &r.share.evidence} {
		if *folder != "" {
			if *folder, err = filepath.Abs(*folder); err != nil {
				return mistake(err.Error())
			}
		}
	}
	if r.options.budget == 0 {
		r.options.budget = engineCheckBudget
	}
	return r, nil
}

// finishEngineCheck prints the report and returns its exit: the runtime not
// reached, else a failed case, else an incomplete one, else done.
func finishEngineCheck(command string, report engineCheckOutput, output io.Writer, asJSON bool, failure error) error {
	if asJSON {
		if err := writeJSON(output, report); err != nil {
			return err
		}
	} else if err := printEngineCheck(output, report); err != nil {
		return err
	}
	if failure != nil {
		return failure
	}
	failed, incomplete := 0, 0
	for _, c := range report.Cases {
		switch c.Result {
		case enginePass:
		case engineFail:
			failed++
		default:
			incomplete++
		}
	}
	switch {
	case failed > 0:
		return &exitError{exitRefusedCall, fmt.Errorf("%s: %s: %d of %d cases failed", command, report.Package, failed, len(report.Cases))}
	case incomplete > 0:
		return &exitError{exitFailed, fmt.Errorf("%s: %s: %d of %d cases incomplete", command, report.Package, incomplete, len(report.Cases))}
	}
	return nil
}

func printEngineCheck(output io.Writer, report engineCheckOutput) error {
	var b strings.Builder
	for _, c := range report.Cases {
		fmt.Fprintf(&b, "%-10s  %s (%s): %s\n", c.Result, c.Case, strings.Join(c.Rules, ", "), c.Reason)
	}
	_, err := io.WriteString(output, b.String())
	return err
}
