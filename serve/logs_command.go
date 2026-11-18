package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"time"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	logging "github.com/openabstractions/abstraction-logging/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-logging/go/logview"
)

const logsUsage = `Usage: openabstractions logs [options]
       openabstractions logs --app NAME [options]
       openabstractions logs follow --requests [options]
       openabstractions logs package [--app NAME] [options]

Read the unified log view: the OA records you may read and this PC's
system logs, merged by time, newest first, for the last hour. NAME is a
registered application name; --app reads that application's records. The
logging service decides every row under its own permission: application-log
for another application's records, a source read for a system log. Rows you
may not read are left out and named once on standard error. It reads no
provider files.

  --app NAME        read one registered application's records
  --source ID       a system log, such as windows/application,
                    windows/system, linux/system-journal or macos/oslog;
                    repeat for more, and oa adds OA records (default: OA
                    records and this platform's application and system logs)
  --level LEVEL     minimum level: debug, info, warn, error, or an integer
  --text TEXT       keep rows whose message or a value contains TEXT, any case
  --since TIME      start of the window, RFC 3339 (default: one hour ago)
  --until TIME      end of the window, RFC 3339 (default: now)
  --follow          begin at the current end and follow later rows
  --tag TAG         require this exact attribute key, or key=value
  --json            emit one ViewRow JSON object per line

--requests reads the runtime's records about this command's own requests
instead, with --contract NAME narrowing them to a module such as inference
or an exact service; --json then emits one record per line.
Ctrl+C stops following. --timeout bounds the whole command; zero means none.
--endpoint and --runtime-program use the common native runtime connection.
`

// logsHistory, logsObserver and logsMemory are the generated reader@2 and
// observer@2 calls, bound to the command's context with WithContext.
type logsHistory interface {
	Read(wire.ApplicationLogTarget, string, int64, int64) (wire.ApplicationLogPage, error)
}
type logsObserver interface {
	Observe(wire.ApplicationLogTarget, string, int64, int64, int64) (wire.ApplicationLogPage, error)
}

// logsMemory reads the runtime's memory rings (reader@2 ReadMemory, LOG-P11).
type logsMemory interface {
	ReadMemory(wire.ApplicationLogTarget, string, int64, int64, bool, int64) (wire.ApplicationMemoryPage, error)
}

// unknownMethod reports a service's unknown_method reply: a runtime that
// predates the method that was called.
func unknownMethod(err error) bool {
	var service *wire.ServiceError
	return errors.As(err, &service) && service.Code == wire.ServiceErrorCodeUnknownMethod
}

// logRecord is one record this program sends to sink@1, with its
// unverified self claim.
func logRecord(level int64, msg string, attrs map[string]string) wire.Record {
	return wire.Record{Schema: 1, Time: wire.FormatTimestamp(time.Now()), Level: level, Msg: msg, Attrs: attrs,
		Identity: []wire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}}}
}

func logsCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && args[0] == "package" {
		return logsPackageCommand(args[1:], output, diagnostics)
	}
	if len(args) == 0 || oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, logsUsage)
		return err
	}
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options serviceOptions
	options.bind(flags)
	var app, contract, level, tag, text, since, until string
	var requests bool
	var follow bool
	var sources sourceList
	flags.BoolVar(&requests, "requests", false, "read records about this native caller")
	flags.StringVar(&contract, "contract", "", "module or exact service filter")
	flags.StringVar(&app, "app", "", "registered application name")
	flags.StringVar(&level, "level", "", "minimum log level")
	flags.StringVar(&tag, "tag", "", "attribute key or key=value")
	flags.StringVar(&since, "since", "", "RFC 3339 lower time bound")
	flags.StringVar(&until, "until", "", "RFC 3339 upper time bound")
	flags.BoolVar(&follow, "follow", false, "follow from the current end")
	flags.StringVar(&text, "text", "", "text a row contains")
	flags.Var(&sources, "source", "native source id")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, "logs", logsUsage, args, err)
	}
	unified := !requests && app == "" && len(positional) == 0
	if !unified {
		app, follow, err = logsSelection(positional, app, follow, requests)
	}
	if err != nil || options.budget < 0 {
		return flagMistake(diagnostics, "logs", logsUsage, "choose one registered application or --requests; timeout must not be negative")
	}
	filter, err := logview.ParseContract(contract, level, tag, since, until)
	if err != nil {
		return flagMistake(diagnostics, "logs", logsUsage, err.Error())
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, "logs", logsUsage)
	if err != nil {
		return err
	}
	if requests {
		ctx, cancel := w.call()
		reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
		cancel()
		if err != nil {
			return notResolved("logs", source, err)
		}
		from := time.Time{}
		if since != "" {
			from, _ = time.Parse(time.RFC3339Nano, since)
		}
		pages := callerLogsHistory{reader: reader.WithContext(w.ctx), since: wire.FormatTimestamp(from), ctx: w.ctx}
		return readLogs(w.ctx, pages, pages, wire.ApplicationLogTarget{}, filter, follow, output, options.asJSON)
	}
	program := ""
	if app != "" {
		ctx, cancel := w.call()
		directory, err := machine.ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
		cancel()
		if err != nil {
			return notResolved("logs", source, err)
		}
		ctx, cancel = w.call()
		program, err = appservice.RegisteredApplicationProgram(ctx, applicationsObserver{directory}, app)
		cancel()
		if err != nil {
			// A provider's name, such as an engine package's, reads the
			// records of the program its declaration starts.
			ctx, cancel = w.call()
			declared, ok := declaredProviderProgram(ctx, machine, app)
			cancel()
			if !ok {
				return err
			}
			program = declared
		}
	}
	selection, err := logsViewSelection(program, sources, level, text, since, until, time.Now())
	if err != nil {
		return flagMistake(diagnostics, "logs", logsUsage, err.Error())
	}
	ctx, cancel := w.call()
	views, err := resolveLogsView(ctx, machine)
	cancel()
	if err != nil && program == "" {
		return notResolved("logs", source, err)
	}
	ask := runtimeLogTarget(program)
	read := func() error {
		if views != nil {
			request := logsViewRequest{selection: selection, filter: filter, follow: follow, asJSON: options.asJSON, ask: ask}
			ask = false
			return readLogsView(w.ctx, views, request, output, diagnostics)
		}
		// A runtime without the view serves one application's records
		// through reader@2.
		return logsApplication(w, machine, source, program, filter, follow, output, options.asJSON)
	}
	if !runtimeLogTarget(program) {
		return read()
	}
	permission := func(ctx context.Context) (*askswire.PermissionApplicationClient, error) {
		return machine.ResolveAsksPermission(ctx, client.Requirements{Scope: client.ScopeLocal})
	}
	return logsWithConsent(w.ctx, read, permission, program, diagnostics)
}

// errLogsNotPermitted marks a read the logging service refused under rights.
var errLogsNotPermitted = errors.New("logs: not permitted")

// runtimeLogTarget reports whether program is the runtime's own program: this
// command's image. The command reads the runtime's records as any program
// does, under an application-log@1 rule (logging LOG-P6, LOG-P11).
func runtimeLogTarget(program string) bool {
	if program == "" {
		return false
	}
	self, err := os.Executable()
	return err == nil && identity.SameSubjectProgram(program, self)
}

// logsWithConsent reads once. When the logging service refuses the read
// under rights, it asks the person for an application-log@1 rule on program
// through abstraction.asks/permission@1, says the outcome, and reads once
// more when the person allows it. A typed block stays a refusal.
func logsWithConsent(ctx context.Context, read func() error, permission func(context.Context) (*askswire.PermissionApplicationClient, error), program string, diagnostics io.Writer) error {
	err := read()
	if !errors.Is(err, errLogsNotPermitted) {
		return err
	}
	asks, perr := permission(ctx)
	if perr != nil {
		fmt.Fprintln(diagnostics, logview.NeedsPersonsAnswer+" No Panel session can ask now.")
		return err
	}
	// Each run makes its own request; the Asks book answers it from a
	// standing refusal or block of the same effect without a new prompt.
	var key [16]byte
	if _, rerr := rand.Read(key[:]); rerr != nil {
		return rerr
	}
	selection := rightswire.PermissionSelection{
		Permission: rightswire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector:   rightswire.ResourceSelector{Kind: rightswire.ResourceSelectorKindOne, Target: wire.EncodeApplicationLogResource(&wire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(program)})}}
	intent := askswire.PermissionIntent{RequestKey: "logs-runtime:" + hex.EncodeToString(key[:]), Selection: &selection, Purpose: "Read the OpenAbstractions runtime's log"}
	fmt.Fprintln(diagnostics, "Asking you to allow this command to read the OpenAbstractions runtime's log.")
	noteNoQuestionWindow(diagnostics)
	out, aerr := asks.WithContext(ctx).Request(intent)
	// Observe waits in the service; an Allow reads permitted once its rule
	// stands. The loop ends with the person's answer or the caller's budget,
	// and pauses between replies a service returns at once.
	for aerr == nil && (out.Outcome == askswire.PermissionOutcomePending || out.Outcome == askswire.PermissionOutcomeAnswered && out.Answer != nil && out.Answer.Option == "allow") {
		asked := time.Now()
		out, aerr = asks.WithContext(ctx).Observe(intent.RequestKey, 25000)
		if pause := 250*time.Millisecond - time.Since(asked); aerr == nil && pause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
		}
	}
	if aerr != nil {
		return aerr
	}
	if out.Outcome != askswire.PermissionOutcomePermitted {
		fmt.Fprintf(diagnostics, "Permission refused: the read stays refused (%s).\n", out.Outcome)
		return err
	}
	fmt.Fprintln(diagnostics, "Allowed. Reading the runtime's log.")
	return read()
}

// publicRecord is record without its private values. The command reads as an
// ordinary program and never prints one (logging LOG-P12).
func publicRecord(record wire.Record) wire.Record {
	for key := range record.Attrs {
		if logstore.PrivateAttr(key) {
			attrs := make(map[string]string, len(record.Attrs))
			for k, v := range record.Attrs {
				if !logstore.PrivateAttr(k) {
					attrs[k] = v
				}
			}
			record.Attrs = attrs
			break
		}
	}
	return record
}

// logsApplication reads one application's records through reader@2: the
// retained history, then the records held in memory only, or the memory
// ring when following.
func logsApplication(w *waiting, machine *client.Machine, source endpointSource, program string, filter logview.RecordFilter, follow bool, output io.Writer, asJSON bool) error {
	ctx, cancel := w.call()
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	cancel()
	if err != nil {
		return notResolved("logs", source, err)
	}
	target := wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionOneApp, Program: program}
	// The application's recent records of every level are in the runtime's
	// memory ring; a runtime that predates it serves the disk alone.
	bound := reader.WithContext(w.ctx)
	if done, err := readMemoryLogs(w.ctx, bound, bound, target, filter, follow, output, asJSON); done {
		return err
	}
	var observer logsObserver
	if follow {
		ctx, cancel := w.call()
		resolved, err := machine.ResolveLoggingObserverV2(ctx, client.Requirements{Scope: client.ScopeLocal})
		cancel()
		if err != nil {
			return notResolved("logs", source, err)
		}
		observer = resolved.WithContext(w.ctx)
	}
	return readLogs(w.ctx, bound, observer, target, filter, follow, output, asJSON)
}

// readMemoryLogs reads one application through the memory ring. Following
// reads the ring alone: it holds every record the application writes, kept
// on disk or not. A listing reads the retained history, then the records
// that stayed in memory only. done is false when the runtime has no memory
// read; nothing was printed then.
func readMemoryLogs(ctx context.Context, history logsHistory, memory logsMemory, target wire.ApplicationLogTarget, filter logview.RecordFilter, follow bool, output io.Writer, asJSON bool) (done bool, err error) {
	cursor := ""
	if follow {
		cursor = "end"
	}
	// One unwaited read learns whether the runtime serves the ring.
	page, err := memory.ReadMemory(target, cursor, 64, 65536, !follow, 0)
	if err != nil {
		if unknownMethod(err) {
			return false, nil
		}
		return true, err
	}
	if page.Outcome == wire.HistoryPageOutcomeUnsupported {
		return false, nil
	}
	if !follow {
		if err := readLogs(ctx, history, nil, target, filter, false, output, asJSON); err != nil {
			return true, err
		}
	}
	for {
		if page.Outcome != wire.HistoryPageOutcomePage {
			return true, logsRefusal(page.Outcome, output)
		}
		if page.Missed && !asJSON {
			if _, err := fmt.Fprintln(output, "Some records left memory before they were read."); err != nil {
				return true, err
			}
		}
		if err := printLogRecords(page.Records, filter, output, asJSON); err != nil {
			return true, err
		}
		if !follow && page.AtEnd {
			return true, nil
		}
		wait := int64(0)
		if follow && page.AtEnd {
			wait = 25000
		}
		if err := ctx.Err(); err != nil {
			return true, err
		}
		if page, err = memory.ReadMemory(target, page.Next, 64, 65536, !follow, wait); err != nil {
			return true, err
		}
	}
}

// logsRefusal prints a refused page's outcome and returns the refusal.
func logsRefusal(outcome wire.HistoryPageOutcome, output io.Writer) error {
	message := "logs: " + outcome.String()
	if outcome == wire.HistoryPageOutcomeGap {
		message = "History gap: retained records may be missing. Start a new logs command to continue."
	}
	refusal := errors.New(message)
	if outcome == wire.HistoryPageOutcomeNotPermitted {
		message = logview.NeedsPersonsAnswer
		refusal = fmt.Errorf("%w: %s", errLogsNotPermitted, message)
	}
	if _, err := fmt.Fprintln(output, message); err != nil {
		return err
	}
	return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: refusal}
}

func printLogRecords(records []wire.Record, filter logview.RecordFilter, output io.Writer, asJSON bool) error {
	for _, record := range records {
		record = publicRecord(record)
		if !filter.Keep(record, logging.GapMessage) {
			continue
		}
		var err error
		if asJSON {
			err = writeLogRecordJSON(output, &record)
		} else {
			_, err = fmt.Fprintf(output, "%s [%d] %s\n", record.Time, record.Level, record.Msg)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func writeLogRecordJSON(output io.Writer, record *wire.Record) error {
	var line bytes.Buffer
	if err := json.Compact(&line, wire.EncodeRecord(record)); err != nil {
		return err
	}
	line.WriteByte('\n')
	_, err := line.WriteTo(output)
	return err
}

// callerLogsHistory reads and follows the records about this caller through
// reader@2's ReadAboutCaller and ObserveAboutCaller; the service waits.
type callerLogsHistory struct {
	reader interface {
		ReadAboutCaller(since, cursor string, maxRecords, maxBytes int64) (wire.ApplicationLogPage, error)
		ObserveAboutCaller(since, cursor string, maxRecords, maxBytes, waitMs int64) (wire.ApplicationLogPage, error)
	}
	since string
	// ctx bounds the pause after an older reader@2's empty page.
	ctx context.Context
}

func (p callerLogsHistory) Read(_ wire.ApplicationLogTarget, cursor string, count, size int64) (wire.ApplicationLogPage, error) {
	return p.reader.ReadAboutCaller(p.since, cursor, count, size)
}

// Observe waits in the service. An earlier reader@2 answers unknown_method;
// the read then falls back to one ReadAboutCaller, and an empty page at the
// end pauses up to one second so a follow does not spin.
func (p callerLogsHistory) Observe(_ wire.ApplicationLogTarget, cursor string, count, size, wait int64) (wire.ApplicationLogPage, error) {
	page, err := p.reader.ObserveAboutCaller(p.since, cursor, count, size, wait)
	var failure *wire.ServiceError
	if !errors.As(err, &failure) || failure.Code != wire.ServiceErrorCodeUnknownMethod {
		return page, err
	}
	page, err = p.reader.ReadAboutCaller(p.since, cursor, count, size)
	if err == nil && page.Outcome == wire.HistoryPageOutcomePage && len(page.Records) == 0 && page.AtEnd && wait > 0 {
		ctx := p.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		pause := min(time.Duration(wait)*time.Millisecond, time.Second)
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	return page, err
}

func logsSelection(positional []string, app string, follow, requests bool) (string, bool, error) {
	if len(positional) > 0 && positional[0] == "follow" {
		follow = true
		positional = positional[1:]
	}
	if len(positional) == 1 && app == "" {
		app = positional[0]
		positional = nil
	}
	if len(positional) != 0 || (app == "") != requests {
		return "", false, errors.New("logs: choose app or requests")
	}
	return app, follow, nil
}

func readLogs(ctx context.Context, reader logsHistory, observer logsObserver, target wire.ApplicationLogTarget, filter logview.RecordFilter, follow bool, output io.Writer, asJSON bool) error {
	cursor := ""
	if follow {
		cursor = "end"
	}
	first := true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var page wire.ApplicationLogPage
		var err error
		if follow && !first {
			page, err = observer.Observe(target, cursor, 64, 65536, 25000)
		} else {
			page, err = reader.Read(target, cursor, 64, 65536)
		}
		first = false
		if err != nil {
			return err
		}
		if page.Outcome != wire.HistoryPageOutcomePage {
			return logsRefusal(page.Outcome, output)
		}
		if err := printLogRecords(page.Records, filter, output, asJSON); err != nil {
			return err
		}
		cursor = page.Next
		if !follow && page.AtEnd {
			return nil
		}
	}
}

// declaredProviderProgram is the program of the provider declared under
// name in the runtime's registry, when exactly one declaration has it.
func declaredProviderProgram(ctx context.Context, machine *client.Machine, name string) (string, bool) {
	registry, err := machine.ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		return "", false
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err != nil || list.Outcome != fwire.DeclarationListOutcomePage {
		return "", false
	}
	program := ""
	for _, state := range list.Declarations {
		if state.Declaration.Name != name {
			continue
		}
		if program != "" || !identity.ValidSubjectProgram(state.Declaration.Program) {
			return "", false
		}
		program = state.Declaration.Program
	}
	return program, program != ""
}
