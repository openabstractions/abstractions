package main

import (
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

const appUsage = `Usage: openabstractions app check <manifest> [options]

Tools for the author of an application manifest (applications@3).

  check <manifest>   compares the manifest with the running application

<manifest> is the manifest JSON file, or a Windows program that embeds it as
the OA_APPLICATION_MANIFEST resource. check prints each declaration defect:
a version outside applications@3 or appmodel@1, a malformed, repeated or
129th command name, and a missing or unrecognised class. It then reads the
running application through applications@3 with your own rights and prints
each declared command the application does not serve with the declared
class. The runtime writes one WARN record for each served command the kept
manifest does not declare; check reads the runtime's records with your own
rights and prints those of this application. The runtime's program is known
from the installed runtime or from --runtime-program.

  --instance ID      a live instance (default: the application's only one)

check accepts --endpoint, --timeout and --json. The endpoint is --endpoint if
given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the installed runtime.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.

Exit codes: 0 done (the application matches its manifest), 1 not now (runtime
not resolved, transport failure, unavailable or no live instance), 2 misuse
(or an unreadable manifest), 3 refused (a defect, a mismatch or a typed
refusal), 4 unknown.
`

type appCheckUndeclared struct {
	Command string `json:"command"`
	Time    string `json:"time"`
}

type appCheckOutput struct {
	Manifest    string               `json:"manifest"`
	Application string               `json:"application"`
	Instance    string               `json:"instance,omitempty"`
	Defects     []string             `json:"defects"`
	NotServed   []string             `json:"not_served"`
	NotDeclared []appCheckUndeclared `json:"not_declared"`
	// Records is "read" when the runtime's records were read, and
	// otherwise why they were not.
	Records string `json:"records"`
}

func appCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(output, appUsage)
		return err
	}
	if len(args) == 0 {
		return oasetup.CommandMistake(diagnostics, "app: a command is required", "openabstractions app --help")
	}
	if args[0] != "check" {
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("app: no command called %q", args[0]), "openabstractions app --help")
	}
	command := "app check"
	if oasetup.ContainsHelp(args[1:]) {
		_, err := io.WriteString(output, appUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	var instance string
	flags.StringVar(&instance, "instance", "", "a live instance of the application")
	positional, err := parsePositional(flags, args[1:])
	if err != nil {
		return badFlag(flags, diagnostics, command, appUsage, args[1:], err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, appUsage, "--timeout must not be negative")
	}
	if len(positional) != 1 {
		return flagMistake(diagnostics, command, appUsage, "name exactly one manifest")
	}
	raw, err := readLocalManifest(positional[0])
	if err != nil {
		return flagMistake(diagnostics, command, appUsage, err.Error())
	}
	report := appCheckOutput{Manifest: positional[0], Defects: []string{}, NotServed: []string{}, NotDeclared: []appCheckUndeclared{}}
	name, declared, defects := manifestDeclarationDefects(raw)
	report.Application, report.Defects = name, defects
	if name == "" {
		report.Records = "no application name"
		return finishAppCheck(command, report, output, options.asJSON, nil)
	}

	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, appUsage)
	if err != nil {
		return err
	}
	gateway, err := applicationsV3Client(w.ctx, machine)
	if err != nil {
		return finishAppCheck(command, report, output, options.asJSON, notResolved(command, source, err))
	}
	if instance == "" {
		if instance, err = onlyLiveInstance(command, gateway, name); err != nil {
			return finishAppCheck(command, report, output, options.asJSON, err)
		}
	}
	report.Instance = instance
	listed, err := gateway.Commands(appmodel.CommandsQuery{Application: name, Instance: instance})
	if err != nil {
		return finishAppCheck(command, report, output, options.asJSON, v3Transport(command, err))
	}
	if listed.Outcome != applications.OutcomePage || listed.Answer == nil {
		return finishAppCheck(command, report, output, options.asJSON, refusal(command, listed.Outcome.String(), listed.Reason))
	}
	if listed.Answer.Outcome != appmodel.ReadingOutcomePage {
		return finishAppCheck(command, report, output, options.asJSON, refusal(command, listed.Answer.Outcome.String(), listed.Answer.Reason))
	}
	served := map[string]bool{}
	for _, spec := range listed.Answer.Commands {
		served[spec.Name] = true
	}
	for _, c := range declared {
		if !served[c.name] {
			report.NotServed = append(report.NotServed, c.name+" ("+c.class+")")
		}
	}
	records, err := appCheckRecords(w.ctx, machine)
	if err != nil {
		// The records are a report; the check of the manifest and the
		// served commands stands without them.
		report.Records = err.Error()
	} else {
		report.Records = "read"
		report.NotDeclared = undeclaredCommands(records, name)
	}
	return finishAppCheck(command, report, output, options.asJSON, nil)
}

// finishAppCheck prints the report and returns its exit: failure when the
// running application could not be checked, else a mismatch, else success.
func finishAppCheck(command string, report appCheckOutput, output io.Writer, asJSON bool, failure error) error {
	if asJSON {
		if err := writeJSON(output, report); err != nil {
			return err
		}
	} else if err := printAppCheck(output, report); err != nil {
		return err
	}
	if failure != nil {
		return failure
	}
	problems := len(report.Defects) + len(report.NotServed) + len(report.NotDeclared)
	if problems != 0 {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %d problems", command, report.Manifest, problems)}
	}
	return nil
}

func printAppCheck(output io.Writer, report appCheckOutput) error {
	var b strings.Builder
	for _, defect := range report.Defects {
		fmt.Fprintf(&b, "manifest: %s\n", defect)
	}
	for _, name := range report.NotServed {
		fmt.Fprintf(&b, "not served: %s\n", name)
	}
	for _, c := range report.NotDeclared {
		fmt.Fprintf(&b, "not declared: %s (record at %s)\n", c.Command, c.Time)
	}
	if report.Instance != "" {
		if report.Records != "read" {
			fmt.Fprintf(&b, "records: not read: %s\n", report.Records)
		}
		if len(report.Defects)+len(report.NotServed)+len(report.NotDeclared) == 0 {
			fmt.Fprintf(&b, "%s instance %s matches %s\n", report.Application, report.Instance, report.Manifest)
		}
	}
	_, err := io.WriteString(output, b.String())
	return err
}

// readLocalManifest reads a manifest JSON file, or the manifest a Windows
// program embeds.
func readLocalManifest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s", pathProblem("manifest", path, err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s", pathProblem("manifest", path, err))
	}
	head := make([]byte, 2)
	if n, _ := f.ReadAt(head, 0); n == 2 && string(head) == "MZ" {
		raw, err := oasetup.ReadApplicationManifestResource(f, info.Size())
		if err != nil {
			return nil, fmt.Errorf("manifest %q: %v", path, err)
		}
		return raw, nil
	}
	raw, err := io.ReadAll(io.LimitReader(f, oasetup.ApplicationManifestMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s", pathProblem("manifest", path, err))
	}
	if len(raw) > oasetup.ApplicationManifestMaxBytes {
		return nil, fmt.Errorf("manifest %q is larger than %d bytes", path, oasetup.ApplicationManifestMaxBytes)
	}
	return raw, nil
}

type declaredCommand struct{ name, class string }

// manifestDeclarationDefects lists every defect of the manifest's command
// declaration in the declaration's order, as the runtime's validation
// (manifest.ParseApplicationManifest) refuses them, and the declared
// commands that are well formed. A manifest without a defect there that
// the generated decoder still refuses reports that refusal.
func manifestDeclarationDefects(raw []byte) (name string, declared []declaredCommand, defects []string) {
	var loose struct {
		Version string `json:"version"`
		Name    string `json:"name"`
		Title   string `json:"title"`
		Offers  *struct {
			Version  string                       `json:"version"`
			Commands []map[string]json.RawMessage `json:"commands"`
		} `json:"offers"`
	}
	defects = []string{}
	if err := json.Unmarshal(raw, &loose); err != nil {
		return "", nil, append(defects, "not a JSON manifest: "+err.Error())
	}
	if loose.Version != "applications@3" {
		defects = append(defects, fmt.Sprintf("version %q is not applications@3", loose.Version))
	}
	if appservice.ReservedApplicationTitle(loose.Title) {
		defects = append(defects, fmt.Sprintf("title %q begins with OpenAbstractions, which the runtime refuses for a registered app; only a package is named \"OpenAbstractions for <App>\"", loose.Title))
	}
	if loose.Offers == nil {
		defects = append(defects, "offers missing")
	} else {
		if !slices.Contains(appmodel.Versions, loose.Offers.Version) {
			defects = append(defects, fmt.Sprintf("offers.version %q is not one of %s", loose.Offers.Version, strings.Join(appmodel.Versions, ", ")))
		}
		seen := map[string]bool{}
		for i, c := range loose.Offers.Commands {
			var commandName, word string
			if json.Unmarshal(c["name"], &commandName) != nil {
				defects = append(defects, fmt.Sprintf("command %d: name missing", i+1))
				continue
			}
			switch {
			case !declaredCommandName(commandName):
				defects = append(defects, commandName+": name malformed")
				continue
			case seen[commandName]:
				defects = append(defects, commandName+": name repeated")
				continue
			case i >= 128:
				defects = append(defects, commandName+": past 128 commands")
				continue
			}
			seen[commandName] = true
			classRaw, present := c["class"]
			if !present {
				defects = append(defects, commandName+": class missing")
				continue
			}
			if json.Unmarshal(classRaw, &word) != nil {
				defects = append(defects, commandName+": class unrecognised")
				continue
			}
			if class, ok := appmodel.ParseCommandClass(word); !ok || !class.Known() {
				defects = append(defects, fmt.Sprintf("%s: class %q unrecognised", commandName, word))
				continue
			}
			declared = append(declared, declaredCommand{commandName, word})
		}
	}
	if len(defects) == 0 {
		if _, err := registrationwire.DecodeManifest(bytes.TrimSpace(raw)); err != nil {
			defects = append(defects, "refused: "+err.Error())
		}
	}
	return loose.Name, declared, defects
}

// declaredCommandName is FAC-M9's <kind>.<verb>, each part a local name.
func declaredCommandName(s string) bool {
	local := func(s string) bool {
		if len(s) < 1 || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
			return false
		}
		for _, c := range s {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
				return false
			}
		}
		return true
	}
	kind, verb, found := strings.Cut(s, ".")
	return found && len(s) <= 128 && local(kind) && local(verb)
}

// appCheckRecords reads the runtime's own records through the application
// log reader, with the caller's own rights (ruling 2026-11-24 item 33). The
// target is OA's runtime program: the program the reader's binding verifies,
// which the installed runtime or --runtime-program names.
func appCheckRecords(ctx context.Context, machine *client.Machine) ([]logwire.Record, error) {
	binding, err := machine.ResolveService(ctx, client.LoggingReaderV2Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	transport := binding.Transport()
	if transport.Server == nil || transport.Server.Program == "" {
		return nil, fmt.Errorf("the runtime's program is unverified; name it with --runtime-program")
	}
	reader := logwire.NewApplicationHistoryReaderClient(transport).WithContext(ctx)
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(transport.Server.Program)}
	// The command is an ordinary program for the runtime's records and asks
	// the person for an application-log rule when it holds none.
	var records []logwire.Record
	read := func() error {
		var err error
		records, err = readApplicationRecords(reader, reader, target)
		return err
	}
	permission := func(ctx context.Context) (*askswire.PermissionApplicationClient, error) {
		return machine.ResolveAsksPermission(ctx, client.Requirements{Scope: client.ScopeLocal})
	}
	return records, logsWithConsent(ctx, read, permission, target.Program, io.Discard)
}

// readApplicationRecords reads the memory ring, which holds the
// application's recent records of every level, and the retained history on
// a runtime without the ring.
func readApplicationRecords(history logsHistory, memory logsMemory, target logwire.ApplicationLogTarget) ([]logwire.Record, error) {
	const pages = 64
	records := []logwire.Record{}
	cursor := ""
	for range pages {
		page, err := memory.ReadMemory(target, cursor, 64, 65536, false, 0)
		if err != nil {
			if unknownMethod(err) {
				break
			}
			return nil, err
		}
		if page.Outcome == logwire.HistoryPageOutcomeUnsupported {
			break
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return nil, historyOutcomeError(page.Outcome)
		}
		records = append(records, page.Records...)
		if page.AtEnd {
			return records, nil
		}
		cursor = page.Next
	}
	cursor = ""
	for range pages {
		page, err := history.Read(target, cursor, 64, 65536)
		if err != nil {
			return nil, err
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return nil, historyOutcomeError(page.Outcome)
		}
		records = append(records, page.Records...)
		if page.AtEnd {
			break
		}
		cursor = page.Next
	}
	return records, nil
}

// historyOutcomeError is a refused page's outcome as an error;
// not_permitted carries errLogsNotPermitted.
func historyOutcomeError(outcome logwire.HistoryPageOutcome) error {
	if outcome == logwire.HistoryPageOutcomeNotPermitted {
		return fmt.Errorf("%w: %s", errLogsNotPermitted, outcome)
	}
	return fmt.Errorf("logs: %s", outcome)
}

// undeclaredCommands names each command the runtime recorded as served by
// application and undeclared, once, at its latest record.
func undeclaredCommands(records []logwire.Record, application string) []appCheckUndeclared {
	latest := map[string]string{}
	for _, r := range records {
		command := r.Attrs[undeclaredCommandKey]
		if r.Msg != undeclaredCommandMessage || r.Level < logwire.LevelWarn || command == "" || r.Attrs[undeclaredApplicationKey] != application {
			continue
		}
		if r.Time > latest[command] {
			latest[command] = r.Time
		}
	}
	out := []appCheckUndeclared{}
	for command, at := range latest {
		out = append(out, appCheckUndeclared{Command: command, Time: at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Command < out[j].Command })
	return out
}
