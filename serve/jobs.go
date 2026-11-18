package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	recipes "github.com/openabstractions/abstraction-job/go/abstraction/job/recipes"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/go/recordfile"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

// callBudget bounds one service call. The waiting budget is the caller's
// --timeout and is independent of it.
var callBudget = 30 * time.Second

// resultSink is the writer a copied result goes through, and linkResults
// whether a result is hard-linked before it is copied; tests slow the one
// and turn off the other to copy through ReadResult.
var (
	resultSink  = func(f *os.File) io.Writer { return f }
	linkResults = true
)

// inventoryPage is the page size for ListWork traversals.
const inventoryPage = 64

// maxAttemptProbe bounds the search for a key's latest attempt. Every attempt is
// an explicit caller retry, so a key with more is refused rather than probed
// without end.
const maxAttemptProbe = 4096

const jobsServiceUsage = `Usage: openabstractions jobs <command>

Lists, watches, cancels and reads the result of this program's own work
through the runtime's job service.

  list [--all]            this program's work; --all needs an operator rule
  show <id> | --key K      observe one operation once
  wait <id> | --key K      follow one operation until it ends
  cancel <id> | --key K    record the intent to cancel, not proof of it
  cancel --all <id>        cancel another program's operation by its id;
                           needs an operator rule
  result <id> --out FILE   copy a complete result out of the runtime
  migrate-legacy           convert legacy job records with an operator mapping

Every command accepts --endpoint, --timeout and --json. The endpoint is
--endpoint if given, else ABSTRACTION_RUNTIME_ENDPOINT if set, else the
installed runtime. --timeout D is a deadline for the whole command; work
still running when it passes continues (exit 6). An operation is named by
its id, or by the request identity --key K [--epoch E] [--attempt N] the
submitting command printed; without --attempt, --key names its latest
attempt.

With --endpoint, --runtime-program PATH verifies that absolute executable under this account.

Exit codes: 0 done, 1 not now (runtime not resolved, transport failure or
unavailable: repeat later), 2 misuse, 3 refused (a typed refusal), 4 unknown
(acceptance or observation uncertain), 5 failed (the work failed or was
cancelled), 6 still waiting, 130 interrupted.

Run "openabstractions jobs migrate-legacy --help" for its own commands and codes.
Learn more: https://github.com/openabstractions/abstraction-job/blob/main/CONTRACT.md
`

// serviceOptions are the flags every service-backed command shares with status.
type serviceOptions struct {
	endpoint, runtimeProgram string
	budget                   time.Duration
	asJSON                   bool
	quiet                    bool
}

func (o *serviceOptions) bind(flags *flag.FlagSet) {
	flags.StringVar(&o.endpoint, "endpoint", "", "runtime bootstrap endpoint (default: the installed runtime)")
	flags.StringVar(&o.runtimeProgram, "runtime-program", "", "with --endpoint, the absolute executable the runtime must run as under this account")
	flags.DurationVar(&o.budget, "timeout", 0, "deadline for the whole command; zero means none")
	flags.BoolVar(&o.asJSON, "json", false, "emit one JSON document on stdout")
}

// machine resolves this command's runtime connection through resolveEndpoint,
// the one rule every command in this program applies: an explicit --endpoint
// is a deliberately supplied provider; ABSTRACTION_RUNTIME_ENDPOINT alone
// connects to the named endpoint unverified, and diagnostics gets the one-line
// notice once (research/packaged-activation/GATEWAY-REFUSAL-2026-09-22.md);
// --runtime-program adds independent current-account and executable proof to an
// explicit endpoint. With neither, this resolves through installation evidence, the trust path
// `status` and `start` use. No command reads a store directory or falls back
// to a local file store.
func (o serviceOptions) machine(diagnostics io.Writer, command, usage string) (*client.Machine, endpointSource, error) {
	endpoint, source := resolveEndpoint(o.endpoint)
	if o.runtimeProgram != "" {
		machine, err := (probeOptions{endpoint: o.endpoint, runtimeProgram: o.runtimeProgram}).machine(diagnostics, command, usage)
		return machine, source, err
	}
	switch source {
	case endpointFromVar:
		warnUnverifiedEndpoint(diagnostics, command, endpoint)
		return client.New(endpoint), source, nil
	case endpointExplicit:
		return client.New(endpoint), source, nil
	default:
		return client.Discover(), source, nil
	}
}

// verifiedMachine binds a readback's named endpoint to the runtime's program
// under the current account. Installed discovery carries its own proof.
func (o serviceOptions) verifiedMachine(diagnostics io.Writer, command, usage string) (*client.Machine, endpointSource, error) {
	endpoint, source := resolveEndpoint(o.endpoint)
	if source != endpointInstalled && o.runtimeProgram == "" {
		return nil, source, flagMistake(diagnostics, command, usage, "a named endpoint requires --runtime-program")
	}
	machine, err := (probeOptions{endpoint: endpoint, runtimeProgram: o.runtimeProgram}).machine(diagnostics, command, usage)
	return machine, source, err
}

func admission() client.Requirements {
	return client.Requirements{Guarantees: api.AdmissionGuarantees}
}

// notResolved reports a binding failure. A verified endpoint that answered as
// a different program, account or process is the runtime this command
// reached, not one that failed to answer; every other resolution failure
// means no runtime answered at all. source names which of the three rules
// resolveEndpoint applies chose the endpoint this command tried, so a person
// who set ABSTRACTION_RUNTIME_ENDPOINT can tell it was honored even when the
// runtime it named did not answer.
func notResolved(command string, source endpointSource, err error) error {
	if cause, ok := runtimeMismatchCause(err.Error()); ok {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s", oasetup.WrongRuntime(command, cause))}
	}
	if isConnectFailure(err) {
		if endpoint, ok := connectFailureText(err.Error()); ok {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: errors.New(noRuntimeListensAt(command, endpoint, source))}
		}
	}
	return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %s (endpoint: %s)\n%w", command, noRuntimeFirstLine, source, err)}
}

// notResolvedEndpoint is notResolved for a call bound to a caller-named
// endpoint, explicit or from ABSTRACTION_RUNTIME_ENDPOINT. A resolve request
// against that endpoint reads a raw unknown_service when the pipe named
// answers a service, not the runtime's resolver, and that refusal names
// neither: the caller reads only "unknown_service" against an endpoint they
// named themselves. Endpoints answer abstraction.facade/endpoint@1 beside
// their own service, so this asks the one that just refused what it serves
// and names it in the typed refusal notResolved still returns.
func notResolvedEndpoint(command, endpoint, program string, source endpointSource, err error) error {
	var refusal *fwire.ServiceError
	if endpoint != "" && errors.As(err, &refusal) && refusal.Code == fwire.ServiceErrorCodeUnknownService {
		if serves := endpointServices(endpoint, program); serves != "" {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %s %s serves %s; the endpoint wants the runtime's resolver endpoint", command, source, endpoint, serves)}
		}
	}
	return notResolved(command, source, err)
}

// endpointServices names every contract endpoint answers, read through
// abstraction.facade/endpoint@1, which every dispatcher answers beside its
// own service, served by program (--runtime-program) on a message endpoint.
// Empty when the endpoint cannot describe itself either.
func endpointServices(endpoint, program string) string {
	transport, err := bootstrap.ServiceTransport(context.Background(), endpoint, program, "")
	if err != nil {
		return ""
	}
	transport.Timeout, transport.MaxFrame, transport.Sessions = 2*time.Second, 1<<20, true
	description, err := fwire.NewEndpointClient(transport).Describe()
	if err != nil || description.Outcome != fwire.DescriptionOutcomeDescribed || len(description.Services) == 0 {
		return ""
	}
	names := make([]string, len(description.Services))
	for i, s := range description.Services {
		names[i] = s.Contract
	}
	return strings.Join(names, ", ")
}

// refusal maps a contract outcome word to its exit code, printing the word as
// the contract spells it.
func refusal(command, outcome, reason string) error {
	code := oasetup.ExitRefusedCall
	switch outcome {
	case "unavailable":
		code = oasetup.ExitUnavailable
	case "unknown":
		code = oasetup.ExitUncertain
	case "not_ready":
		code = oasetup.ExitWaiting
	case "gap":
		code = oasetup.ExitNotResolved
	}
	if reason == "" {
		return &oasetup.ExitError{Code: code, Err: fmt.Errorf("%s: %s", command, outcome)}
	}
	return &oasetup.ExitError{Code: code, Err: fmt.Errorf("%s: %s: %s", command, outcome, reason)}
}

// waiting carries a bounded wait's own budget alongside the interrupt that
// stops waiting without stopping the work.
type waiting struct {
	ctx      context.Context
	signaled context.Context
	stop     func()
}

// newWaiting bounds a command. Interrupting it ends the wait, never the work:
// the runtime holds `abstraction.job/caller-exit@1`.
func newWaiting(budget time.Duration) *waiting {
	signaled, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	ctx, cancel := signaled, func() {}
	if budget > 0 {
		ctx, cancel = context.WithTimeout(signaled, budget)
	}
	return &waiting{ctx: ctx, signaled: signaled, stop: func() { cancel(); stopSignals() }}
}

// call bounds one service call inside the waiting budget.
// callFunc is call in the shape timeoutOf reads.
func (w *waiting) callFunc() func() (context.Context, context.CancelFunc) {
	return func() (context.Context, context.CancelFunc) {
		ctx, cancel := w.call()
		return ctx, context.CancelFunc(cancel)
	}
}

func (w *waiting) call() (context.Context, func()) {
	budget := callBudget
	if deadline, ok := w.ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < budget {
			budget = remaining
		}
	}
	if budget <= 0 {
		budget = time.Millisecond
	}
	return context.WithTimeout(w.ctx, budget)
}

// long bounds a call that lasts as long as its work, such as copying a
// many-gigabyte result: only the command's own budget, which is none unless
// --timeout names one. A per-call bound shorter than the work stopped
// `models host --get` copying LTX-2.5's 22 GiB transformer (R31, 2026-11-12).
func (w *waiting) long() (context.Context, func()) {
	return context.WithCancel(w.ctx)
}

// expired names why a wait ended without the work ending.
func (w *waiting) expired(command, id string) error {
	if w.signaled.Err() != nil {
		return &oasetup.ExitError{Code: oasetup.ExitInterrupted, Err: fmt.Errorf("%s: interrupted; the work continues: openabstractions jobs wait %s", command, id)}
	}
	return &oasetup.ExitError{Code: oasetup.ExitWaiting, Err: fmt.Errorf("%s: still running: openabstractions jobs wait %s", command, id)}
}

// followWait is the wait_ms of one follow read: the budget left, at most the
// 30 s a follow read waits. Zero means the budget has ended.
func (w *waiting) followWait() int64 {
	deadline, ok := w.ctx.Deadline()
	if !ok {
		return 30000
	}
	return min(max(time.Until(deadline).Milliseconds(), 0), 30000)
}

// pause waits a sixtieth of the next follow read's wait before a read that
// follows a lost connection. It returns the waiting context's error when the
// budget or an interrupt ends the wait first.
func (w *waiting) pause() error {
	timer := time.NewTimer(time.Duration(w.followWait()) * time.Millisecond / 60)
	defer timer.Stop()
	select {
	case <-w.ctx.Done():
		return w.ctx.Err()
	case <-timer.C:
		return nil
	}
}

// JSON projections. The generated contract types carry no JSON names, and the
// documented command output uses the contract's own field spelling.
type jsonIdentity struct {
	Key          string `json:"key"`
	HistoryEpoch string `json:"history_epoch"`
	// Attempt numbers explicit retries of one key; zero is the original request (JOB-A7).
	Attempt int64 `json:"attempt"`
}
type jsonReceipt struct {
	Identity           jsonIdentity `json:"identity"`
	LogicalOwner       string       `json:"logical_owner"`
	OperationID        string       `json:"operation_id"`
	AcceptedGuarantees []string     `json:"accepted_guarantees"`
	HistoryRetentionMs int64        `json:"history_retention_ms"`
}
type jsonProgress struct {
	Done  int64 `json:"done"`
	Total int64 `json:"total"`
}
type jsonFailure struct {
	Classification string `json:"classification"`
	Message        string `json:"message"`
	// The typed cause the contract words, e.g. digest_mismatch. It crosses the
	// wire and is recorded, so a reader that drops it loses why the work ended.
	Cause string `json:"cause,omitempty"`
}
type jsonSnapshot struct {
	Receipt               jsonReceipt  `json:"receipt"`
	State                 string       `json:"state"`
	Progress              jsonProgress `json:"progress"`
	CancellationRequested bool         `json:"cancellation_requested"`
	Failure               *jsonFailure `json:"failure,omitempty"`
	// Label is the operation's display label, the caller's or one the runtime
	// derived when label_derived is true (JOB-A12). Absent when neither exists.
	Label        string `json:"label,omitempty"`
	LabelDerived bool   `json:"label_derived,omitempty"`
	// Waiting is the word naming what holds unfinished work, such as
	// network:metered (JOB-A15). Absent when nothing holds it.
	Waiting string `json:"waiting,omitempty"`
}

func projectReceipt(r api.Receipt) jsonReceipt {
	guarantees := r.AcceptedGuarantees
	if guarantees == nil {
		guarantees = []string{}
	}
	return jsonReceipt{Identity: jsonIdentity{Key: r.Identity.Key, HistoryEpoch: r.Identity.HistoryEpoch, Attempt: r.Identity.Attempt},
		LogicalOwner: r.LogicalOwner, OperationID: r.OperationID, AcceptedGuarantees: guarantees, HistoryRetentionMs: r.HistoryRetentionMs}
}

func projectSnapshot(s *api.OperationSnapshot) *jsonSnapshot {
	if s == nil {
		return nil
	}
	out := &jsonSnapshot{Receipt: projectReceipt(s.Receipt), State: s.State.String(),
		Progress: jsonProgress{Done: s.Progress.Done, Total: s.Progress.Total}, CancellationRequested: s.CancellationRequested,
		Label: s.Label, LabelDerived: s.LabelDerived && s.Label != "", Waiting: describeWaiting(s)}
	if s.Failure != nil {
		out.Failure = &jsonFailure{Classification: s.Failure.Classification.String(), Message: s.Failure.Message, Cause: string(s.Failure.Cause)}
	}
	return out
}

func writeJSON(output io.Writer, document any) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(document)
}

// describeFailure is the one-line form of a snapshot's failure, for tables. The
// typed cause leads when there is one: it is the contract's own word for why the
// work ended, and the message only explains it.
func describeFailure(s *api.OperationSnapshot) string {
	if s == nil || s.Failure == nil {
		return "-"
	}
	if s.Failure.Cause != "" {
		return s.Failure.Classification.String() + "/" + string(s.Failure.Cause) + ": " + s.Failure.Message
	}
	return s.Failure.Classification.String() + "/" + s.Failure.Message
}

// describeLabel is the human form of a snapshot's display label (JOB-A12). A
// derived label ends in "(derived)". A label outside the contract's limits,
// which a conforming runtime never sends, is shown as "-" so it cannot reshape
// the terminal output.
func describeLabel(s *api.OperationSnapshot) string {
	text, err := acceptanceprovider.NormalizeLabel(s.Label)
	if err != nil || text == "" {
		return "-"
	}
	if s.LabelDerived {
		return text + " (derived)"
	}
	return text
}

// describeWaiting is the snapshot's waiting word (JOB-A15), or "" when nothing
// holds the work. A word outside the contract's alphabet, which a conforming
// runtime never sends, reads as an unnamed wait so it cannot reshape output.
func describeWaiting(s *api.OperationSnapshot) string {
	word := s.Waiting
	if word == "" {
		return ""
	}
	if len(word) > 64 || strings.IndexFunc(word, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("_-.:", c))
	}) >= 0 {
		return "unnamed"
	}
	return word
}

// labelWithWaiting is the label cell of `jobs list`: the label, then what
// holds the work when something does.
func labelWithWaiting(s *api.OperationSnapshot) string {
	if word := describeWaiting(s); word != "" {
		return describeLabel(s) + " (waiting: " + word + ")"
	}
	return describeLabel(s)
}

// describeIdentity is the human form of a request identity.
func describeIdentity(id api.RequestIdentity) string {
	return fmt.Sprintf("%s @ %s attempt %d", id.Key, id.HistoryEpoch, id.Attempt)
}

// printSnapshot is the human form of one observed operation.
func printSnapshot(output io.Writer, s *api.OperationSnapshot) error {
	if _, err := fmt.Fprintf(output, "%s\n  job        %s\n  label      %s\n  identity   %s\n  owner      %s\n  progress   %d / %d\n",
		s.State, s.Receipt.OperationID, describeLabel(s), describeIdentity(s.Receipt.Identity), s.Receipt.LogicalOwner,
		s.Progress.Done, s.Progress.Total); err != nil {
		return err
	}
	if word := describeWaiting(s); word != "" {
		if _, err := fmt.Fprintf(output, "  waiting    %s\n", word); err != nil {
			return err
		}
	}
	if s.CancellationRequested {
		if _, err := fmt.Fprintln(output, "  cancel     requested"); err != nil {
			return err
		}
	}
	if s.Failure != nil {
		if _, err := fmt.Fprintf(output, "  failure    %s\n", describeFailure(s)); err != nil {
			return err
		}
	}
	return nil
}

// terminalExit maps an ended state onto its exit code. A live state returns nil.
// errJobCancelled marks the error of a job that ended cancelled.
var errJobCancelled = errors.New("the job was cancelled")

// taggedError is err that also is tag for errors.Is.
type taggedError struct {
	error
	tag error
}

func (t taggedError) Is(target error) bool { return target == t.tag }
func (t taggedError) Unwrap() error        { return t.error }

func terminalExit(command string, s *api.OperationSnapshot) error {
	switch s.State {
	case api.WorkStateComplete:
		return nil
	case api.WorkStateFailed, api.WorkStateCancelled:
		err := fmt.Errorf("%s: %s", command, s.State)
		if s.Failure != nil {
			err = fmt.Errorf("%s: %s: %s", command, s.State, describeFailure(s))
		}
		if s.State == api.WorkStateCancelled {
			err = taggedError{err, errJobCancelled}
		}
		return &oasetup.ExitError{Code: oasetup.ExitEnded, Err: err}
	}
	return nil
}

// parsePositional accepts flags anywhere among positional arguments, the way
// the commands these replace accepted them. Go's flag package stops at the
// first positional, which would refuse `download <url> --out DIR`.
func parsePositional(flags *flag.FlagSet, args []string) ([]string, error) {
	positional := []string{}
	rest := args
	for {
		if err := flags.Parse(rest); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, flags.Arg(0))
		rest = flags.Args()[1:]
	}
}

// jobSelector is how a person names one operation: the operation id the
// submitting command printed, or the request identity itself.
type jobSelector struct {
	id         string
	key        string
	epoch      string
	attempt    int64
	attemptSet bool
}

func (s *jobSelector) bind(flags *flag.FlagSet) {
	flags.StringVar(&s.key, "key", "", "request key of the operation (skips the inventory scan)")
	flags.StringVar(&s.epoch, "epoch", "", "history epoch of --key (default: the current epoch)")
	flags.Int64Var(&s.attempt, "attempt", 0, "attempt of --key (default: the latest attempt)")
}

func (s *jobSelector) parse(diagnostics io.Writer, command, usage string, flags *flag.FlagSet, positional []string) error {
	flags.Visit(func(f *flag.Flag) { s.attemptSet = s.attemptSet || f.Name == "attempt" })
	switch len(positional) {
	case 0:
		if s.key == "" {
			return flagMistake(diagnostics, command, usage, "name an operation id, or --key K")
		}
	case 1:
		if s.key != "" {
			return flagMistake(diagnostics, command, usage, "an operation id and --key name two different things")
		}
		s.id = positional[0]
		if s.id == "" {
			return flagMistake(diagnostics, command, usage, "empty operation id")
		}
	default:
		return flagMistake(diagnostics, command, usage, "unexpected arguments")
	}
	if s.key == "" && s.epoch != "" {
		return flagMistake(diagnostics, command, usage, "--epoch names the epoch of --key")
	}
	if s.key == "" && s.attemptSet {
		return flagMistake(diagnostics, command, usage, "--attempt names an attempt of --key")
	}
	if s.attempt < 0 {
		return flagMistake(diagnostics, command, usage, "--attempt must not be negative")
	}
	return nil
}

// resolveIdentity turns the selector into the request identity the operations
// contract needs. An operation id is found by traversing this caller's own
// inventory; an id outside this scope is a refusal, never a silent empty result.
// A key without --attempt names its latest attempt.
func resolveIdentity(w *waiting, command string, source endpointSource, machine *client.Machine, jobs client.Binding, selector jobSelector) (api.RequestIdentity, error) {
	if selector.key != "" {
		id := api.RequestIdentity{Key: selector.key, HistoryEpoch: selector.epoch, Attempt: selector.attempt}
		if id.HistoryEpoch == "" {
			call, done := w.call()
			window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).GetHistoryWindow()
			done()
			if err != nil {
				return api.RequestIdentity{}, notResolved(command, source, err)
			}
			id.HistoryEpoch = window.HistoryEpoch
		}
		if !selector.attemptSet {
			latest, err := latestAttempt(w, command, jobs, id)
			if err != nil {
				return api.RequestIdentity{}, err
			}
			id.Attempt = latest.attempt
		}
		return id, nil
	}
	snapshots, err := listScope(w, command, source, machine)
	if err != nil {
		return api.RequestIdentity{}, err
	}
	for i := range snapshots {
		if snapshots[i].Receipt.OperationID == selector.id {
			return snapshots[i].Receipt.Identity, nil
		}
	}
	return api.RequestIdentity{}, &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: invalid: %s names no work this program submitted in this account", command, selector.id)}
}

func resolveOperations(w *waiting, command string, source endpointSource, machine *client.Machine) (client.Binding, error) {
	call, done := w.call()
	defer done()
	jobs, err := machine.ResolveService(call, client.JobOperationsContract, admission())
	if err != nil {
		return client.Binding{}, notResolved(command, source, err)
	}
	return jobs, nil
}

// listScope traverses this caller's inventory completely. A gap restarts the
// traversal once; a second gap is a failure, never a partial list presented as
// the whole.
func listScope(w *waiting, command string, source endpointSource, machine *client.Machine) ([]api.OperationSnapshot, error) {
	call, done := w.call()
	inventory, err := machine.ResolveJobInventory(call, admission())
	done()
	if err != nil {
		return nil, notResolved(command, source, err)
	}
	return listAll(w, command, func(ctx context.Context, cursor string, limit int64) (api.InventoryPage, error) {
		return inventory.WithContext(ctx).ListWork(cursor, limit)
	})
}

// listAccount traverses every program's work in this account through the job
// operator profile, which the runtime decides by the inventory.read rule.
func listAccount(w *waiting, command string, source endpointSource, machine *client.Machine) ([]api.OperationSnapshot, error) {
	call, done := w.call()
	operator, err := machine.ResolveJobOperator(call, admission())
	done()
	if err != nil {
		return nil, notResolved(command, source, err)
	}
	return listAll(w, command, func(ctx context.Context, cursor string, limit int64) (api.InventoryPage, error) {
		return operator.WithContext(ctx).ListAccountWork(cursor, limit)
	})
}

type pageReader func(ctx context.Context, cursor string, limit int64) (api.InventoryPage, error)

func listAll(w *waiting, command string, inventory pageReader) ([]api.OperationSnapshot, error) {
	for attempt := 0; attempt < 2; attempt++ {
		snapshots, restart, err := traverse(w, command, inventory)
		if err != nil {
			return nil, err
		}
		if !restart {
			return snapshots, nil
		}
	}
	return nil, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: gap: the inventory changed under two complete traversals", command)}
}

func traverse(w *waiting, command string, inventory pageReader) ([]api.OperationSnapshot, bool, error) {
	var snapshots []api.OperationSnapshot
	seen := map[string]bool{}
	cursor := ""
	for {
		call, done := w.call()
		page, err := inventory(call, cursor, inventoryPage)
		done()
		if err != nil {
			return nil, false, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		switch page.Outcome {
		case api.InventoryOutcomePage:
		case api.InventoryOutcomeGap:
			return nil, true, nil
		default:
			return nil, false, refusal(command, page.Outcome.String(), "")
		}
		for i := range page.Snapshots {
			if id := page.Snapshots[i].Receipt.OperationID; !seen[id] {
				seen[id] = true
				snapshots = append(snapshots, page.Snapshots[i])
			}
		}
		if page.Complete {
			return snapshots, false, nil
		}
		cursor = page.Next
	}
}

// observe reads one operation's current state. Observation seals nothing, so it
// is safe to repeat.
func observe(w *waiting, command string, jobs client.Binding, id api.RequestIdentity) (*api.OperationSnapshot, error) {
	call, done := w.call()
	result, err := api.NewOperationControlClient(jobs.Transport()).WithContext(call).ObserveWork(id)
	done()
	if err != nil {
		if w.ctx.Err() != nil {
			return nil, w.expired(command, id.Key)
		}
		return nil, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if result.Outcome != api.ObservationOutcomeObserved {
		return nil, refusal(command, result.Outcome.String(), "the runtime holds no observable acceptance for this identity")
	}
	return result.Snapshot, nil
}

// attemptEvidence is what the runtime holds for the newest attempt of a key.
type attemptEvidence struct {
	found    bool
	attempt  int64
	sealed   bool                   // definitely_not_accepted
	snapshot *api.OperationSnapshot // present when the attempt was accepted
}

// describe names the attempt's state for a person deciding whether to retry.
func (e attemptEvidence) describe() string {
	switch {
	case !e.found:
		return "no attempt exists"
	case e.sealed:
		return fmt.Sprintf("attempt %d was definitely not accepted", e.attempt)
	}
	return fmt.Sprintf("attempt %d is %s", e.attempt, e.snapshot.State)
}

// latestAttempt finds the newest attempt of id's key and epoch the runtime holds
// evidence for (JOB-A7), starting at attempt zero. ObserveWork never seals an
// identity, so probing an absent attempt leaves it presentable; Reconcile would
// seal it and is never used here. The provider stays the judge of eligibility:
// evidence read here only chooses which attempt to present.
func latestAttempt(w *waiting, command string, jobs client.Binding, id api.RequestIdentity) (attemptEvidence, error) {
	var latest attemptEvidence
	for n := int64(0); n < maxAttemptProbe; n++ {
		id.Attempt = n
		call, done := w.call()
		result, err := api.NewOperationControlClient(jobs.Transport()).WithContext(call).ObserveWork(id)
		done()
		if err != nil {
			if w.ctx.Err() != nil {
				return latest, w.expired(command, id.Key)
			}
			return latest, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		switch result.Outcome {
		case api.ObservationOutcomeObserved:
			latest = attemptEvidence{found: true, attempt: n, snapshot: result.Snapshot}
		case api.ObservationOutcomeDefinitelyNotAccepted:
			latest = attemptEvidence{found: true, attempt: n, sealed: true}
		case api.ObservationOutcomeUnknown:
			return latest, nil
		default:
			return latest, refusal(command, result.Outcome.String(), fmt.Sprintf("observing attempt %d of %s", n, id.Key))
		}
	}
	return latest, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %s has more than %d attempts", command, id.Key, maxAttemptProbe)}
}

// jobFollower is the operations@1 long-poll pair a wait reads through.
type jobFollower interface {
	FollowJob(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error)
	FollowWork(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error)
}

// operationsFollower reads a binding's follows through the generated
// operations client.
type operationsFollower struct{ client.Binding }

func (f operationsFollower) FollowJob(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return api.NewOperationControlClient(f.Transport()).WithContext(ctx).FollowJob(id, after, waitMS)
}

func (f operationsFollower) FollowWork(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return api.NewOperationControlClient(f.Transport()).WithContext(ctx).FollowWork(id, after, waitMS)
}

// follow waits for the work to end or the waiting budget to. Each read waits
// at the runtime for the next change after the cursor the last one returned.
// Without report it follows the job's own state (FollowJob, JOB-N3); with
// report it follows progress too (FollowWork, JOB-N2) and reports each
// change. A runtime that predates the follow read answers unsupported.
func follow(w *waiting, command string, jobs jobFollower, id api.RequestIdentity, report func(*api.OperationSnapshot) error) (*api.OperationSnapshot, error) {
	read := jobs.FollowJob
	if report != nil {
		read = jobs.FollowWork
	}
	var last *api.OperationSnapshot
	expired := func() error {
		if last != nil {
			return w.expired(command, last.Receipt.OperationID)
		}
		return w.expired(command, id.Key)
	}
	after := ""
	for {
		wait := w.followWait()
		if w.ctx.Err() != nil || after != "" && wait == 0 {
			return last, expired()
		}
		page, err := read(w.ctx, id, after, wait)
		if err != nil {
			if w.ctx.Err() != nil {
				return last, expired()
			}
			var service *api.ServiceError
			if errors.As(err, &service) && service.Code == api.ServiceErrorCodeUnknownMethod {
				return last, refusal(command, "unsupported", "this runtime cannot follow work; update OpenAbstractions")
			}
			if errors.As(err, &service) {
				return last, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			// A dropped connection or a restarting runtime: read again from the
			// same cursor once a share of the remaining wait has passed. A
			// restarted runtime answers gap, which re-reads the present state.
			if err := w.pause(); err != nil {
				return last, expired()
			}
			continue
		}
		switch page.Outcome {
		case api.WorkObservationOutcomeChanged:
		case api.WorkObservationOutcomeUnchanged:
			continue
		case api.WorkObservationOutcomeGap:
			// The runtime restarted: a fresh read returns the present state.
			after = ""
			continue
		case api.WorkObservationOutcomeUnsupported:
			return last, refusal(command, "unsupported", "this runtime cannot follow work; update OpenAbstractions")
		default:
			return last, refusal(command, page.Outcome.String(), "the runtime holds no observable acceptance for this identity")
		}
		after = page.Next
		snapshot := page.Snapshot
		if report != nil && (last == nil || last.State != snapshot.State || last.Progress != snapshot.Progress) {
			if err := report(snapshot); err != nil {
				return snapshot, err
			}
		}
		last = snapshot
		switch snapshot.State {
		case api.WorkStateComplete, api.WorkStateFailed, api.WorkStateCancelled:
			return snapshot, nil
		}
	}
}

// copyResult writes a complete result to the chosen sink. It first asks the
// runtime to hard-link the result at <sink>.part (job JOB-A17), which costs
// no copy when the sink is on the job store's volume; any other outcome
// copies through ReadResult. verify, when supplied, inspects the partial
// file before it replaces the sink.
func copyResult(w *waiting, command string, jobs client.Binding, id api.RequestIdentity, sink string, verify func(string) error) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(sink), 0o700); err != nil {
		return 0, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	partial := sink + ".part"
	if !linkResults {
		//unchecked: a missing partial is the state the copy wants
		os.Remove(partial)
	} else if written, linked := linkResult(w, jobs, id, partial); linked {
		return written, finishResult(w, command, partial, sink, verify)
	}
	file, err := os.Create(partial)
	if err != nil {
		return 0, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	// The copy's many reads reuse verified connections to the runtime, and
	// each read must come from the job service's logical owner.
	transport := jobs.Transport()
	transport.Sessions = true
	call, done := w.long()
	window, copyErr := api.NewRecoverableAcceptanceClient(transport).WithContext(call).GetHistoryWindow()
	var copied recipes.CopyResultOutput
	if copyErr == nil {
		copied, copyErr = recipes.CopyResult(call, transport, recipes.CopyResultInput{Identity: id, Owner: window.LogicalOwner, Destination: resultSink(file), Parallel: 16})
	}
	done()
	written := copied.Written
	closeErr := file.Close()
	if copyErr != nil {
		//unchecked: best-effort temp-file cleanup on an error path that already returns a definite error
		os.Remove(partial)
		var step *recipes.StepError
		if errors.As(copyErr, &step) {
			if read, ok := step.Response.(api.ResultRead); ok && read.Outcome != api.ResultOutcomeData {
				return written, resultRefusal(command, read.Outcome.String())
			}
		}
		var service *api.ServiceError
		if errors.As(copyErr, &service) {
			return written, resultRefusal(command, string(service.Code))
		}
		return written, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, copyErr)}
	}
	if closeErr != nil {
		//unchecked: best-effort temp-file cleanup on an error path that already returns a definite error
		os.Remove(partial)
		return written, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, closeErr)}
	}
	return written, finishResult(w, command, partial, sink, verify)
}

// linkResult asks the runtime for a hard link of the result at partial. A
// leftover partial from an earlier run is removed first, since the link
// needs a free name. Every outcome but linked, a call error included, leaves
// the copy to the caller.
func linkResult(w *waiting, jobs client.Binding, id api.RequestIdentity, partial string) (int64, bool) {
	// A leftover may be an earlier link: layout.Unlink keeps the result's
	// read-only mark on its other names.
	if err := layout.Unlink(partial); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, false
	}
	call, done := w.call()
	result, err := api.NewOperationControlClient(jobs.Transport()).WithContext(call).LinkResult(id, filepath.Clean(partial))
	done()
	if err != nil || result.Outcome != api.LinkOutcomeLinked {
		return 0, false
	}
	return result.Size, true
}

// finishResult verifies partial, when verify is supplied, and renames it
// over sink. A refused or failed partial is removed.
func finishResult(w *waiting, command, partial, sink string, verify func(string) error) error {
	if verify != nil {
		if err := verify(partial); err != nil {
			//unchecked: best-effort temp-file cleanup on an error path that already returns a definite error
			layout.Unlink(partial)
			return err
		}
	}
	call, done := w.call()
	// A real-time scanner holding the fresh file delays the replace within
	// the call's deadline.
	err := recordfile.Replace(call, partial, sink)
	done()
	if err != nil {
		//unchecked: best-effort temp-file cleanup on an error path that already returns a definite error
		layout.Unlink(partial)
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	return nil
}

// resultRefusal words a result read's outcome. `unavailable` after a completed
// operation does not establish that the result is gone (JOB-A10).
func resultRefusal(command, outcome string) error {
	switch outcome {
	case api.ResultOutcomeNotReady.String():
		return &oasetup.ExitError{Code: oasetup.ExitWaiting, Err: fmt.Errorf("%s: not_ready: the work has not produced a result yet", command)}
	case api.ResultOutcomeUnavailable.String():
		return &oasetup.ExitError{Code: oasetup.ExitUnavailable, Err: fmt.Errorf("%s: unavailable: the result could not be read; repeat this command later", command)}
	}
	return refusal(command, outcome, "the runtime refused the result read")
}

// jobsServiceCommand dispatches the service-backed subcommands. migrate-legacy
// keeps its own parsing, output and exit codes.
func jobsServiceCommand(sub string, args []string, output, diagnostics io.Writer) error {
	command := "jobs " + sub
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, jobsServiceUsage)
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	var selector jobSelector
	var sink *string
	var all *bool
	if sub != "list" {
		selector.bind(flags)
	}
	if sub == "list" || sub == "cancel" {
		all = flags.Bool("all", false, "every program's work in this account, decided by a rights rule")
	}
	if sub == "result" {
		sink = flags.String("out", "", "directory or file the result is copied into")
	}
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, jobsServiceUsage, args, err)
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, jobsServiceUsage, "--timeout must not be negative")
	}
	if sub == "list" {
		if len(positional) != 0 {
			return flagMistake(diagnostics, command, jobsServiceUsage, "unexpected arguments")
		}
		return jobsList(options, diagnostics, *all, output)
	}
	if sub == "cancel" && *all {
		attempt := false
		flags.Visit(func(f *flag.Flag) { attempt = attempt || f.Name == "attempt" })
		if len(positional) != 1 || selector.key != "" || selector.epoch != "" || attempt {
			return flagMistake(diagnostics, command, jobsServiceUsage, "--all: name exactly one operation id; another program's request key means nothing here")
		}
		return jobsCancelOperation(options, diagnostics, positional[0], output)
	}
	if err := selector.parse(diagnostics, command, jobsServiceUsage, flags, positional); err != nil {
		return err
	}
	var file string
	if sub == "result" {
		if file, err = resultFile(diagnostics, command, jobsServiceUsage, *sink); err != nil {
			return err
		}
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, jobsServiceUsage)
	if err != nil {
		return err
	}
	jobs, err := resolveOperations(w, command, source, machine)
	if err != nil {
		return err
	}
	id, err := resolveIdentity(w, command, source, machine, jobs, selector)
	if err != nil {
		return err
	}
	switch sub {
	case "show":
		return jobsShow(w, command, jobs, id, options, output)
	case "wait":
		return jobsWait(w, command, jobs, id, options, output)
	case "cancel":
		return jobsCancel(w, command, jobs, id, options, output)
	default:
		return jobsResult(w, command, jobs, id, file, options, output)
	}
}

func jobsList(options serviceOptions, diagnostics io.Writer, all bool, output io.Writer) error {
	const command = "jobs list"
	w := newWaiting(options.budget)
	defer w.stop()
	list := listScope
	if all {
		list = listAccount
	}
	machine, source, err := options.machine(diagnostics, command, jobsServiceUsage)
	if err != nil {
		return err
	}
	snapshots, err := list(w, command, source, machine)
	if err != nil {
		return err
	}
	if options.asJSON {
		document := struct {
			Snapshots []*jsonSnapshot `json:"snapshots"`
		}{Snapshots: []*jsonSnapshot{}}
		for i := range snapshots {
			document.Snapshots = append(document.Snapshots, projectSnapshot(&snapshots[i]))
		}
		return writeJSON(output, document)
	}
	return printSnapshots(output, snapshots)
}

// printSnapshots is the human table of `jobs list`. LABEL names what each
// operation is fetching; a label the runtime derived ends in "(derived)", and
// work held by a condition adds "(waiting: <word>)" (JOB-A15).
func printSnapshots(output io.Writer, snapshots []api.OperationSnapshot) error {
	if len(snapshots) == 0 {
		_, err := fmt.Fprintln(output, "no work submitted by this program in this account.")
		return err
	}
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "OPERATION\tSTATE\tPROGRESS\tATTEMPT\tLABEL\tKEY\tFAILURE"); err != nil {
		return err
	}
	for i := range snapshots {
		s := &snapshots[i]
		if _, err := fmt.Fprintf(table, "%s\t%s\t%d/%d\t%d\t%s\t%s\t%s\n", s.Receipt.OperationID, s.State,
			s.Progress.Done, s.Progress.Total, s.Receipt.Identity.Attempt, labelWithWaiting(s), s.Receipt.Identity.Key, describeFailure(s)); err != nil {
			return err
		}
	}
	return table.Flush()
}

func jobsShow(w *waiting, command string, jobs client.Binding, id api.RequestIdentity, options serviceOptions, output io.Writer) error {
	snapshot, err := observe(w, command, jobs, id)
	if err != nil {
		return err
	}
	if options.asJSON {
		return writeJSON(output, struct {
			Snapshot *jsonSnapshot `json:"snapshot"`
		}{projectSnapshot(snapshot)})
	}
	// show reports what it observed whatever the state; the state is the answer.
	return printSnapshot(output, snapshot)
}

func jobsWait(w *waiting, command string, jobs client.Binding, id api.RequestIdentity, options serviceOptions, output io.Writer) error {
	var report func(*api.OperationSnapshot) error
	if !options.asJSON {
		report = func(s *api.OperationSnapshot) error {
			_, err := fmt.Fprintf(output, "%-10s %d / %d\n", s.State, s.Progress.Done, s.Progress.Total)
			return err
		}
	}
	snapshot, err := follow(w, command, operationsFollower{jobs}, id, report)
	if err != nil {
		return err
	}
	if options.asJSON {
		if err := writeJSON(output, struct {
			Snapshot *jsonSnapshot `json:"snapshot"`
		}{projectSnapshot(snapshot)}); err != nil {
			return err
		}
	}
	return terminalExit(command, snapshot)
}

// jobsCancelOperation records cancellation intent on any program's operation
// through the job operator profile, which the runtime decides by the
// acceptance.cancel rule (JOB-A13). The submitter observes the result.
func jobsCancelOperation(options serviceOptions, diagnostics io.Writer, operationID string, output io.Writer) error {
	const command = "jobs cancel --all"
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, jobsServiceUsage)
	if err != nil {
		return err
	}
	call, done := w.call()
	operator, err := machine.ResolveJobOperator(call, admission())
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	call, done = w.call()
	result, err := operator.WithContext(call).CancelOperation(operationID)
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if options.asJSON {
		if err := writeJSON(output, struct {
			Operation string `json:"operation"`
			Outcome   string `json:"outcome"`
		}{operationID, result.Outcome.String()}); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(output, "%s %s\n", operationID, result.Outcome); err != nil {
		return err
	}
	switch result.Outcome {
	case api.OperatorCancellationOutcomeRequested, api.OperatorCancellationOutcomeAlreadyTerminal:
		return nil
	}
	return refusal(command, result.Outcome.String(), "the runtime recorded no cancellation intent")
}

// jobsCancel records intent. Completion may win the race, so the command
// observes once afterwards and prints what it found (JOB-A6).
func jobsCancel(w *waiting, command string, jobs client.Binding, id api.RequestIdentity, options serviceOptions, output io.Writer) error {
	call, done := w.call()
	result, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).CancelWork(id)
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	switch result.Outcome {
	case api.CancellationOutcomeRequested, api.CancellationOutcomeAlreadyTerminal:
	default:
		return refusal(command, result.Outcome.String(), "the runtime recorded no cancellation intent")
	}
	snapshot, observeErr := observe(w, command, jobs, id)
	if options.asJSON {
		if err := writeJSON(output, struct {
			Outcome  string        `json:"outcome"`
			Snapshot *jsonSnapshot `json:"snapshot,omitempty"`
		}{result.Outcome.String(), projectSnapshot(snapshot)}); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(output, "%s\n", result.Outcome); err != nil {
			return err
		}
		if snapshot != nil {
			if err := printSnapshot(output, snapshot); err != nil {
				return err
			}
		}
	}
	return observeErr
}

func jobsResult(w *waiting, command string, jobs client.Binding, id api.RequestIdentity, sink string, options serviceOptions, output io.Writer) error {
	snapshot, err := observe(w, command, jobs, id)
	if err != nil {
		return err
	}
	switch snapshot.State {
	case api.WorkStateComplete:
	case api.WorkStateFailed, api.WorkStateCancelled:
		return terminalExit(command, snapshot)
	default:
		return &oasetup.ExitError{Code: oasetup.ExitWaiting, Err: fmt.Errorf("%s: not complete: openabstractions jobs wait %s", command, snapshot.Receipt.OperationID)}
	}
	written, err := copyResult(w, command, jobs, id, sink, nil)
	if err != nil {
		return err
	}
	if options.asJSON {
		return writeJSON(output, struct {
			Snapshot *jsonSnapshot `json:"snapshot"`
			Out      string        `json:"out"`
			Bytes    int64         `json:"bytes"`
		}{projectSnapshot(snapshot), sink, written})
	}
	_, err = fmt.Fprintf(output, "complete   %d bytes\n  %s\n", written, sink)
	return err
}

// resultFile checks that `jobs result --out` names a file. A job result carries
// no file name: the name belongs to whoever binds the bytes to a file, and a
// command that did not submit the work does not know it. A directory is refused
// before anything is sent, rather than filled with an invented name.
func resultFile(diagnostics io.Writer, command, usage, out string) (string, error) {
	if out == "" {
		return "", flagMistake(diagnostics, command, usage, "--out is required")
	}
	if isDirectory(out) {
		return "", flagMistake(diagnostics, command, usage, fmt.Sprintf("--out %s is a directory; the runtime keeps no file name for a result, so name the file", out))
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		return "", flagMistake(diagnostics, command, usage, fmt.Sprintf("--out: %v", err))
	}
	return absolute, nil
}

// isDirectory reports whether --out names a directory: ".", "..", a trailing
// separator or an existing directory.
func isDirectory(out string) bool {
	if out == "." || out == ".." || strings.HasSuffix(out, string(os.PathSeparator)) || strings.HasSuffix(out, "/") {
		return true
	}
	info, err := os.Stat(out)
	return err == nil && info.IsDir()
}

// sinkPath turns `download --out` into the file the result is written to. A
// directory takes the name the command derived from the URL it submitted.
func sinkPath(diagnostics io.Writer, command, usage, out, name string) (string, error) {
	if out == "" {
		out = "."
	}
	if name == "" {
		name = "download.bin"
	}
	if isDirectory(out) {
		out = filepath.Join(out, name)
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		return "", flagMistake(diagnostics, command, usage, fmt.Sprintf("--out: %v", err))
	}
	return absolute, nil
}
