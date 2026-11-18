package main

import (
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const engineUsage = `Usage: openabstractions engine check <package> [options]
       openabstractions engine install <name> [--archive <zip>] [--version <v>] [--json]

Tools for engine packages (provider kit KIT-PK1).

  check <package>   runs the engine conformance profile against a runtime
                    of its own
  install <name>    makes the engine Catalog's package <name> present on
                    this PC

install takes the package's archive from --archive, from a copy beside this
command, or through the runtime's Download service. A package with a
provider program of its own comes as its package root, zipped: the release
table this installation carries gives that archive's address, size and
SHA-256, and the root's oa-engine.json must be the Catalog's by SHA-256. A
version without a release table row offers no download; install then takes
the root's zip from beside this command, or names it. Any other package's
archive is the one the Catalog names by size and SHA-256. What happens next
follows what the archive holds:

  a package root   with its own provider program goes whole into this
                   account's engine folder, and its own declaration
                   registers its providers; the answer names them
  a host-launched  package goes into OA's engine folder,
                   engines/packages/<name>/<version>, as proven, read-only
                   build folders that its host finds
  no provider      a package whose engine needs a provider program of its
                   own and that brings none is refused; nothing is written

--version picks a Catalog version. --json prints the answer as one JSON
document: package, version, folder and providers.

<package> is a package root: declaration.json, oa-engine.json and the
provider program, as adopters/engine-template/pack.py root makes it and the
installer places it. check starts its own isolated runtime from this
command's program, in a scratch folder under this account's temporary
folder, and is its operator. It reads the root's SHA256SUMS and
declaration.json against its files, starts each provider the declaration
names on that runtime from the root, and makes one call for each service the
provider declares. Your own runtime never sees the package or any rule check
writes.

Each provider starts with its declared words and --runtime-program, the one
word a runtime adds, and its account folders point into the scratch folder.
--model NAME declares a model for the provider's first profile and --model
PROFILE=NAME for that profile. --model PATH and --model PROFILE=PATH host
that model file for the check, for a package that serves the models its
users already have; --provider NAME checks that one provider,
--part ROLE=PATH and --option NAME=VALUE are passed to each provider, and
the words after -- go to each provider checked:

  openabstractions engine check package-root --model my-model -- --model my-model

Files after -- whose SHA-256 are the files of one offer in the root's
models.json are that offer's model. check links them into a picture store of
its own, never copying or changing them, and reads that store with the
inventoryd beside this command, as Setup reads a person's picture models. Its
runtime hosts the offer as a person's runtime does, and check makes one small
picture or answer with it and reads it back. The files must be on the same
drive as the temporary folder. Without them, check starts a picture provider
alone and makes no picture.

A failed call reads the provider's last records, which
"openabstractions logs --app <provider name>" shows on your own runtime.

check prints one line per case: PASS, FAIL or INCOMPLETE, the case, its rules
and the reason. A case check did not reach is INCOMPLETE and never passes.
When check ends, on an error or an interrupt too, it stops its runtime and
removes the scratch folder; the next check removes one a killed check left.

check accepts --timeout, --output and --json. --timeout bounds the whole
check; the default is 10 minutes. --output DIR writes each answer a call
gets, a picture, a sound or a text, to a new file in DIR, and the case line
names the file; without it check keeps no answer. Each case line that made
a call gives its times as the check measured them: loading, until the
engine's first step, first result and the whole call.

Exit codes: 0 done (every case passed), 1 not now (check's own runtime did
not start), 2 misuse (or no package root), 3 refused (a case failed), 5
failed (a case is incomplete).
`

// The results of one engine profile case.
const (
	enginePass       = "PASS"
	engineFail       = "FAIL"
	engineIncomplete = "INCOMPLETE"
	// engineWarn passes, with something the engine's author should know.
	engineWarn = "WARN"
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
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, engineUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "engine: a command is required", "openabstractions engine --help")
	}
	if args[0] == "install" {
		if oasetup.ContainsHelp(args[1:]) {
			_, err := io.WriteString(output, engineUsage)
			return err
		}
		return engineInstall(args[1:], output, diagnostics)
	}
	if args[0] != "check" {
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("engine: no command called %q", args[0]), "openabstractions engine --help")
	}
	const command = "engine check"
	if oasetup.ContainsHelp(args[1:]) {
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
	if !isPackageRoot(check.dir) {
		return flagMistake(diagnostics, command, engineUsage, check.dir+" is no package root: it holds no declaration.json. pack.py root makes one")
	}
	report, failure := check.runRoot(command)
	return finishEngineCheck(command, report, output, request.options.asJSON, failure)
}

// engineCheckRequest is what check's command line asks for.
type engineCheckRequest struct {
	dir string
	// extra are --part ROLE=PATH and --option NAME=VALUE, given to each
	// provider checked.
	extra   []string
	options serviceOptions
	// models, provider and words are a package root's: the models declared
	// for each profile, the one provider checked, and the words after --
	// given to each provider checked.
	models   []string
	provider string
	words    []string
	// output is the absolute folder --output names.
	output string
}

// parseEngineCheck reads check's options: the package root, the budget and
// output form, the models, the one provider, and the parts, options and
// words given to each provider.
func parseEngineCheck(command string, args []string, diagnostics io.Writer) (engineCheckRequest, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var r engineCheckRequest
	if i := slices.Index(args, "--"); i >= 0 {
		args, r.words = args[:i], slices.Clone(args[i+1:])
	}
	var models repeated
	flags.Var(&models, "model", "a package root's model, declared for each profile its provider serves")
	flags.StringVar(&r.provider, "provider", "", "the one provider of a package root to check")
	flags.DurationVar(&r.options.budget, "timeout", 0, "deadline for the whole check")
	flags.BoolVar(&r.options.asJSON, "json", false, "emit one JSON document on stdout")
	flags.StringVar(&r.output, "output", "", "the folder the calls' answers are written to")
	var parts, opts repeated
	flags.Var(&parts, "part", "the model's part file, ROLE=PATH")
	flags.Var(&opts, "option", "a manifest option, NAME=VALUE")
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
	if r.output != "" {
		abs, err := filepath.Abs(r.output)
		if err != nil {
			return mistake("--output names no folder: " + r.output)
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			return mistake("--output names a file, not a folder: " + abs)
		}
		r.output = abs
	}
	r.dir = positional[0]
	for _, model := range models {
		if !modelPathLike(model) {
			continue
		}
		path := model
		if p, v, scoped := strings.Cut(model, "="); scoped && !strings.ContainsAny(p, `/\`) {
			path = v
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return mistake("--model names no model file: " + path)
		}
	}
	r.models = models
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
		case enginePass, engineWarn:
		case engineFail:
			failed++
		default:
			incomplete++
		}
	}
	switch {
	case failed > 0:
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %d of %d cases failed", command, report.Package, failed, len(report.Cases))}
	case incomplete > 0:
		return &oasetup.ExitError{Code: oasetup.ExitFailed, Err: fmt.Errorf("%s: %s: %d of %d cases incomplete", command, report.Package, incomplete, len(report.Cases))}
	}
	return nil
}

func printEngineCheck(output io.Writer, report engineCheckOutput) error {
	var b strings.Builder
	for _, c := range report.Cases {
		if len(c.Rules) == 0 {
			fmt.Fprintf(&b, "%-10s  %s: %s\n", c.Result, c.Case, c.Reason)
			continue
		}
		fmt.Fprintf(&b, "%-10s  %s (%s): %s\n", c.Result, c.Case, strings.Join(c.Rules, ", "), c.Reason)
	}
	_, err := io.WriteString(output, b.String())
	return err
}
