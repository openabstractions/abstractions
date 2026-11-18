// Package diagnostic writes one bounded row per helper process to the state folder's
// helper-lifecycle.json: its start, presence losses, readmissions and end, in closed vocabularies.
package diagnostic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
)

const Name = "helper-lifecycle.json"

// Hosts start and end several helpers within one second, for example a host
// reconnecting two sessions while starting a third and probing its
// catalogue. One write attempt has the ordinary budget; a helper's own end and
// its establishment retry within a longer bound so contention cannot erase them.
const (
	attempt     = 250 * time.Millisecond
	finalBudget = 2 * time.Second
)

type key struct{}

// With returns ctx carrying d, which the Observe functions record into.
func With(ctx context.Context, d *Diagnostic) context.Context {
	return context.WithValue(ctx, key{}, d)
}

// From is the record ctx carries, or nil.
func From(ctx context.Context) *Diagnostic {
	d, _ := ctx.Value(key{}).(*Diagnostic)
	return d
}

// Root is the state folder the record is kept in.
func (d *Diagnostic) Root() fileid.Handle { return d.root }

// SetParent names the context whose end is recorded as parent_end.
func (d *Diagnostic) SetParent(ctx context.Context) {
	if d != nil {
		d.parent = ctx
	}
}

// Snapshot is a copy of the record as it stands.
func (d *Diagnostic) Snapshot() Record {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.record
	if out.Receiving != nil {
		receiving := *out.Receiving
		out.Receiving = &receiving
	}
	return out
}

// Close ends the record.
func (d *Diagnostic) Close() { d.close() }

// hostThread is a host program's thread identifier as receiving records it: a UUID.
var hostThread = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func Observe(ctx context.Context, phase string, err error) {
	d := From(ctx)
	if d != nil && d.parent != nil && d.parent.Err() != nil && errors.Is(err, context.Canceled) {
		phase, err = "parent_end", d.parent.Err()
	}
	d.observe(phase, chatpresence.LossWord(err))
}

// Loss records a presence loss the connection recovers from. It
// is not an end: the row keeps its phase, counts the loss and names its cause.
func Loss(ctx context.Context, err error, canonical bool) {
	d := From(ctx)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal || d.parked {
		return
	}
	if d.record.Losses < 1000000 {
		d.record.Losses++
	}
	d.record.LastLoss = chatpresence.Verdict(err)
	d.record.LastLossStep = ""
	if step := chatpresence.Step(err); chatpresence.ValidStep(step) {
		d.record.LastLossStep = step
	}
	d.record.LastLossGate = "source"
	if canonical {
		d.record.LastLossGate = "canonical"
	}
	d.persist()
}

// AdmissionEnd records a final verdict as this row's end: phase
// admission_end, the verdict as its cause and the step that received it.
// Receiving reads stopped with reason admission_refused, replacing an
// earlier stop reason: the verdict is final, and it is why receiving never resumes.
// It reports whether this call parked the connection's record first; a
// connection without a record reports true.
func AdmissionEnd(ctx context.Context, err error) bool {
	d := From(ctx)
	if d == nil {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal || d.parked {
		return false
	}
	if step := chatpresence.Step(err); chatpresence.ValidStep(step) {
		d.record.LastLossStep = step
	}
	if r := d.record.Receiving; r != nil && (r.Stage != "stopped" || r.Reason != "admission_refused") {
		stopped := *r
		stopped.Stage, stopped.Reason = "stopped", "admission_refused"
		if validReceiving(&stopped) {
			d.record.Receiving = &stopped
		}
	}
	// The process keeps serving: the row says
	// admission_end now, and its later end records connection_end with the
	// same verdict as cause.
	d.parked = true
	d.record.Phase, d.record.Cause = "admission_end", chatpresence.Verdict(err)
	if !validRows([]Record{d.record}) {
		d.record.Cause = "error"
	}
	d.persistWithin(finalBudget)
	return true
}

// Readmitted counts a re-admission of the same context.
func Readmitted(ctx context.Context) {
	d := From(ctx)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal || d.parked {
		return
	}
	if d.record.Readmitted < 1000000 {
		d.record.Readmitted++
	}
	d.persist()
}

// Panic writes a recovered panic and its stack to stderr, which the
// host keeps in its MCP server log. Stacks name code, never request contents.
func Panic(where string, recovered any) {
	//unchecked: diagnostic on a recovered fault; stderr has no fallback destination
	fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: recovered panic in %s: %v\n%s", os.Getpid(), where, recovered, debug.Stack())
}

// Established marks a connection that outlived its first presence
// renewal. Host catalogue probes end within seconds and never reach it.
// The mark is written once, off the presence loop, so its bounded write never
// delays a renewal.
func Established(ctx context.Context) {
	d := From(ctx)
	if d == nil || !d.establishing.CompareAndSwap(false, true) {
		return
	}
	d.writes.Go(d.establish)
}

// Every generated Messages outcome names an inbox cause, including held.
// One bounded snapshot, rather than an event log. Missing terminal metadata
// proves no exit cause: the process may have been killed before it could write.
// An established row without an end is a working connection that was killed
// or crashed; an unestablished one is usually a host's short catalogue probe.
type Record struct {
	PID         int        `json:"pid"`
	Birth       string     `json:"birth,omitempty"`
	ImageSHA256 string     `json:"image_sha256"`
	Phase       string     `json:"phase"`
	Cause       string     `json:"cause"`
	Established bool       `json:"established,omitempty"`
	Receiving   *Receiving `json:"receiving,omitempty"`
	// Binding describes the existing host lifecycle call, never admission
	// or host approval. It retains no launch/session metadata or error text.
	Binding *Binding `json:"binding,omitempty"`
	// WatchHealth is untrusted host telemetry for this helper's own context.
	// It supplies no native admission, routing or readiness conclusion.
	WatchHealth *WatchHealth `json:"watch_health,omitempty"`
	// Losses counts presence losses the connection survived, Readmitted the
	// re-admissions that followed, and LastLoss names the latest cause.
	Losses     uint32 `json:"losses,omitempty"`
	Readmitted uint32 `json:"readmitted,omitempty"`
	LastLoss   string `json:"last_loss,omitempty"`
	// LastLossGate identifies the failed presence owner. It grants no admission.
	LastLossGate string `json:"last_loss_gate,omitempty"`
	// LastLossStep names the presence step of the latest loss, or of the
	// final verdict that ended the helper.
	LastLossStep string `json:"last_loss_step,omitempty"`
	// Gone marks a row whose process ended without recording an end: another
	// helper found its PID gone or reused. The host killed it or it crashed.
	Gone bool `json:"gone,omitempty"`
}

type WatchHealth struct {
	Claim   string `json:"claim"`
	Context string `json:"context"`
}

type Binding struct {
	Stage  string `json:"stage"`
	Result string `json:"result"`
	Reason string `json:"reason"`
}

func validBinding(r *Binding) bool {
	if r == nil {
		return true
	}
	switch r.Stage {
	case "awaiting_start":
		return r.Result == "none" && (r.Reason == "none" || r.Reason == "invalid_child_session")
	case "start":
		if r.Result == "pending" {
			return r.Reason == "none"
		}
		if r.Result == "observed" {
			return r.Reason == "none"
		}
		if r.Result != "unavailable" {
			return false
		}
		switch r.Reason {
		case "invalid_request", "invalid_child_session", "binding_unavailable", "retired", "receiver_completed", "receiver_deadline", "receiver_cancelled", "receiver_eof", "receiver_error":
			return true
		}
		return strings.HasPrefix(r.Reason, "receiver_inbox_") && chatpresence.ValidInboxCause(strings.TrimPrefix(r.Reason, "receiver_inbox_"))
	case "end":
		return (r.Result == "ended" || r.Result == "retired") && r.Reason == "none" || r.Result == "unavailable" && (r.Reason == "metadata_mismatch" || r.Reason == "adapter_key")
	}
	return false
}

func ObserveBinding(ctx context.Context, stage, result, reason string) {
	next := Binding{Stage: stage, Result: result, Reason: reason}
	if !validBinding(&next) {
		return
	}
	d := From(ctx)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// The first call exposes an in-flight start. Once a start outcome is held,
	// repeated correlation calls retain it until their actual outcome changes.
	if next.Stage == "start" && next.Result == "pending" && d.record.Binding != nil && d.record.Binding.Stage == "start" && d.record.Binding.Result != "pending" {
		return
	}
	if d.terminal || d.record.Binding != nil && *d.record.Binding == next {
		return
	}
	d.record.Binding = &next
	d.persist()
}

func ObserveWatchHealth(ctx context.Context, claim, nativeContext string) {
	if ctx.Err() != nil || WatchHealthText(claim) == "" || !chatpresence.RoutingContext.MatchString(nativeContext) {
		return
	}
	d := From(ctx)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal {
		return
	}
	next := WatchHealth{Claim: claim, Context: nativeContext}
	if d.record.WatchHealth != nil && *d.record.WatchHealth == next {
		return
	}
	d.record.WatchHealth = &next
	d.persist()
}

type Receiving struct {
	Stage         string `json:"stage"`
	Reason        string `json:"reason"`
	Thread        string `json:"thread,omitempty"`
	Context       string `json:"context,omitempty"`
	QueueAttempts uint32 `json:"queue_attempts"`
	QueueResult   string `json:"queue_result"`
}

// Updates the existing bounded C1 snapshot. Only closed events and our own
// routing labels are retained; errors, request metadata and contents stay out.
func ObserveReceiving(ctx context.Context, event, thread, nativeContext string) {
	d := From(ctx)
	if d == nil {
		return
	}
	if thread != "" && !hostThread.MatchString(thread) || nativeContext != "" && !chatpresence.RoutingContext.MatchString(nativeContext) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.parked {
		// Receiving stopped with the final verdict.
		return
	}
	next := Receiving{Stage: "unavailable", Reason: "missing_thread_metadata", QueueResult: "none"}
	if d.record.Receiving != nil {
		next = *d.record.Receiving
	}
	bound := next.Thread != ""
	if thread != "" {
		if next.Thread != "" && next.Thread != thread {
			return
		}
		next.Thread = thread
	}
	if nativeContext != "" {
		if bound && next.Context != "" && next.Context != nativeContext {
			return
		}
		next.Context = nativeContext
	}
	previousStage, previousReason := next.Stage, next.Reason
	switch event {
	case "unavailable_missing_thread_metadata":
		next.Stage, next.Reason = "unavailable", "missing_thread_metadata"
		if next.Thread != "" {
			next.Stage = "stopped"
		}
	case "selecting_cli":
		next.Stage, next.Reason = "selecting_cli", "none"
	case "cli_unavailable":
		next.Stage, next.Reason = "stopped", "cli_unavailable"
	case "watching":
		next.Stage, next.Reason = "watching", "none"
	case "observation_unavailable":
		next.Stage, next.Reason = "stopped", "observation_unavailable"
	case "recovering_unknown", "recovering_unavailable":
		next.Stage, next.Reason = "recovering", event
	case "observation_invalid", "observation_forbidden", "observation_recovery_expired", "binding_unavailable":
		next.Stage, next.Reason = "stopped", event
	case "context_changed":
		next.Stage, next.Reason = "stopped", "context_changed"
	case "queue_attempt":
		next.Stage, next.Reason, next.QueueResult = "queue", "queue_attempt", "pending"
		if next.QueueAttempts < 1000000 {
			next.QueueAttempts++
		}
	case "queue_accepted":
		next.Stage, next.Reason, next.QueueResult = "queue", "queue_accepted", "accepted"
	case "queue_unknown":
		next.Stage, next.Reason, next.QueueResult = "stopped", "queue_unknown", "unknown"
	case "unavailable_connection_closed":
		next.Stage, next.Reason = "stopped", "connection_closed"
	case "unavailable_receiver_stopped":
		next.Stage = "stopped"
		if next.Reason == "none" {
			next.Reason = "receiver_stopped"
		}
	case "resuming":
		// The supervisor starts a stopped receiver again on the same thread.
		next.Stage, next.Reason = "recovering", "recovering_unavailable"
		if next.Thread == "" || next.Context == "" {
			return
		}
	case "legacy_replaced":
		next.Context = chatpresence.LegacyReplacement(nativeContext)
		if next.Context == "" {
			return
		}
		next.Stage, next.Reason = "recovering", "recovering_unavailable"
	default:
		return
	}
	// Cancellation aftermath retains the initiating closed reason. QueueResult
	// still records an in-flight dispatch whose effect became uncertain.
	if previousStage == "stopped" && previousReason != "none" && event != "resuming" && event != "legacy_replaced" {
		next.Stage, next.Reason = previousStage, previousReason
	}
	if !validReceiving(&next) {
		return
	}
	if d.record.Receiving != nil && *d.record.Receiving == next {
		return
	}
	d.record.Receiving = &next
	d.persist()
}

func validReceiving(r *Receiving) bool {
	if r == nil {
		return true
	}
	if r.QueueAttempts > 1000000 || r.Thread != "" && !hostThread.MatchString(r.Thread) || r.Context != "" && !chatpresence.RoutingContext.MatchString(r.Context) {
		return false
	}
	switch r.Stage {
	case "unavailable", "selecting_cli", "watching", "recovering", "queue", "stopped":
	default:
		return false
	}
	switch r.Reason {
	case "none", "missing_thread_metadata", "thread_changed", "cli_unavailable", "observation_unavailable", "observation_invalid", "observation_forbidden", "observation_recovery_expired", "binding_unavailable", "recovering_unknown", "recovering_unavailable", "context_changed", "queue_attempt", "queue_accepted", "queue_unknown", "connection_closed", "receiver_stopped", "admission_refused":
	default:
		return false
	}
	switch r.QueueResult {
	case "none":
	case "pending", "accepted", "unknown":
		if r.QueueAttempts == 0 {
			return false
		}
	default:
		return false
	}
	if (r.Stage == "selecting_cli" || r.Stage == "watching" || r.Stage == "recovering" || r.Stage == "queue") && (r.Thread == "" || r.Context == "") {
		return false
	}
	return true
}

type Diagnostic struct {
	mu       sync.Mutex
	parent   context.Context
	root     fileid.Handle
	record   Record
	terminal bool
	// parked marks a final verdict recorded while the process serves on.
	parked       bool
	establishing atomic.Bool
	// writes are the marks still being written, which Close waits for.
	writes sync.WaitGroup
	// deadline is the deadline of the caller that created this record, or
	// zero. A write may use what remains of it; see budget.
	deadline time.Time
	// base carries the creating caller's values without its cancellation:
	// a helper's end is recorded after its caller is done.
	base context.Context
}

// budget is the time one write may take: the ordinary budget,
// or what remains of the creating caller's deadline when that is longer. A
// helper started by its host has no such deadline and keeps the ordinary one.
func writeBudget(deadline time.Time, ordinary time.Duration) time.Duration {
	if !deadline.IsZero() {
		if rest := time.Until(deadline); rest > ordinary {
			return rest
		}
	}
	return ordinary
}

// New opens this helper's record under the caller's context alone: a helper
// started without a deadline waits as long as opening takes. A record that
// cannot be opened writes one log line with the step and its cause.
func New(caller context.Context, state, program string) *Diagnostic {
	if caller.Err() != nil {
		log.Printf("helper record: not opened at start: the caller ended")
		return nil
	}
	deadline, _ := caller.Deadline()
	root, _, err := setupio.Open(caller, state, true)
	if err != nil {
		log.Printf("helper record: not opened at the state folder: %v", openCause(caller, err))
		return nil
	}
	image, err := fileid.Open(caller, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		root.Close()
		log.Printf("helper record: not opened at the program file: %v", openCause(caller, err))
		return nil
	}
	defer image.Close()
	if image.FileID().IsDir() {
		root.Close()
		log.Printf("helper record: not opened at the program file: it is a folder")
		return nil
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(image.File(), (512<<20)+1))
	if err != nil || n > 512<<20 || caller.Err() != nil {
		root.Close()
		switch {
		case caller.Err() != nil:
			log.Printf("helper record: not opened at the program hash: the caller ended")
		case err != nil:
			log.Printf("helper record: not opened at the program hash: the program file could not be read")
		default:
			log.Printf("helper record: not opened at the program hash: the program is larger than 512 MiB")
		}
		return nil
	}
	d := &Diagnostic{root: root, record: Record{PID: os.Getpid(), Birth: birth(), ImageSHA256: hex.EncodeToString(hash.Sum(nil)), Phase: "started", Cause: "unproved"}, deadline: deadline, base: context.WithoutCancel(caller)}
	// Initial publication belongs to the creating caller. Later terminal
	// writes retain their own budget so they can record that caller's end.
	writeCtx, stopWrite := context.WithTimeout(caller, writeBudget(deadline, attempt))
	_ = d.persistContext(writeCtx)
	stopWrite()
	if caller.Err() != nil {
		d.close()
		log.Printf("helper record: not opened after its first write: the caller ended")
		return nil
	}
	return d
}

// openCause names why an open failed without its path: the caller's end, or
// the error's kind.
func openCause(caller context.Context, err error) string {
	switch {
	case caller.Err() != nil:
		return "the caller ended"
	case errors.Is(err, os.ErrNotExist):
		return "not found"
	case errors.Is(err, os.ErrPermission):
		return "access denied"
	default:
		return "it could not be opened"
	}
}

func (d *Diagnostic) close() {
	if d != nil {
		d.writes.Wait()
		d.root.Close()
	}
}

func (d *Diagnostic) observe(phase, cause string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal {
		return
	}
	d.terminal = true
	if d.parked {
		// A parked connection ends: the verdict stays the cause.
		phase, cause = "connection_end", d.record.Cause
	}
	d.record.Phase, d.record.Cause = phase, cause
	if !validRows([]Record{d.record}) {
		// Retain the phase when a cause word falls outside the closed vocabulary.
		d.record.Cause = "error"
	}
	d.persistWithin(finalBudget)
}

func (d *Diagnostic) establish() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal || d.record.Established {
		return
	}
	d.record.Established = true
	d.persistWithin(finalBudget)
}

func (d *Diagnostic) persist() bool {
	ctx, cancel := context.WithTimeout(d.base, writeBudget(d.deadline, attempt))
	defer cancel()
	return d.persistContext(ctx) == nil
}

// persistWithin retries until the snapshot holds this record or the budget
// ends. Each failed write changed nothing, so a later attempt is safe.
func (d *Diagnostic) persistWithin(budget time.Duration) bool {
	ctx, cancel := context.WithTimeout(d.base, writeBudget(d.deadline, budget))
	defer cancel()
	for {
		if d.persistContext(ctx) == nil {
			return true
		}
		// Another helper holds the snapshot; try again after a sixty-fourth of
		// this write's budget.
		timer := time.NewTimer(writeBudget(d.deadline, budget) / 64)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func (d *Diagnostic) persistContext(ctx context.Context) error {
	if !setupio.Current(ctx, []setupio.IdentityRef{d.root}) {
		return errors.New("helper lifecycle state changed")
	}
	// CAS captures/refuses link and replacement races at its native boundary.
	// A bounded recent-process array also preserves concurrent helper outcomes.
	return cas.ChangeLimitContext(ctx, filepath.Join(d.root.FileID().Path(), Name), 16<<10, func(raw []byte) ([]byte, error) {
		// Only this build's own row must be valid. A row from another build of
		// the helper, for example one with a newer cause word during an
		// upgrade, stays byte for byte as that build wrote it.
		if !validRows([]Record{d.record}) {
			return nil, errors.New("invalid helper lifecycle metadata")
		}
		var rows []json.RawMessage
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &rows); err != nil {
				return nil, err
			}
		}
		own, err := json.Marshal(d.record)
		if err != nil {
			return nil, err
		}
		decoded := make([]Record, len(rows))
		mine := -1
		for i, row := range rows {
			// A row that does not decode keeps zero identity and never matches.
			_ = json.Unmarshal(row, &decoded[i])
			if decoded[i].PID == d.record.PID && decoded[i].Birth == d.record.Birth && decoded[i].ImageSHA256 == d.record.ImageSHA256 {
				mine = i
			}
		}
		markGone(rows, decoded, d.record.PID)
		if mine >= 0 {
			rows[mine] = own
			return json.Marshal(rows)
		}
		for len(rows) >= 16 {
			victim := victim(decoded)
			rows = append(rows[:victim:victim], rows[victim+1:]...)
			decoded = append(decoded[:victim:victim], decoded[victim+1:]...)
		}
		return json.Marshal(append(rows, own))
	})
}

// markGone marks rows still at started whose process has ended, so a
// helper the host killed, or one that crashed, no longer reads as running.
// Only rows this build validates are rewritten; others stay byte for byte.
func markGone(rows []json.RawMessage, decoded []Record, self int) {
	for i := range rows {
		row := decoded[i]
		if row.Phase != "started" || row.Gone || row.PID == self || row.Birth == "" || !validRows([]Record{row}) {
			continue
		}
		if !processGone(row.PID, row.Birth) {
			continue
		}
		row.Gone = true
		if raw, err := json.Marshal(row); err == nil {
			rows[i], decoded[i] = raw, row
		}
	}
}

// victim drops, oldest first: a gone row that never
// established, which is usually a host's catalogue probe the host killed; an
// ended row that never established; an unestablished row without an end. A
// live connection that worked survives a burst of probes; otherwise the
// oldest row goes.
func victim(rows []Record) int {
	for _, wanted := range []func(Record) bool{
		func(row Record) bool { return row.Gone && !row.Established },
		func(row Record) bool { return row.Phase != "started" && !row.Established },
		func(row Record) bool { return row.Gone },
		func(row Record) bool { return row.Phase == "started" && !row.Established },
	} {
		for i, row := range rows {
			if wanted(row) {
				return i
			}
		}
	}
	return 0
}

// Read returns the rows this build understands. A row another
// build wrote with a newer word is left out rather than hiding every row.
// legacy names the key an older helper wrote its binding under; a row with
// no binding takes that key's record.
func Read(ctx context.Context, state string, legacy ...string) []Record {
	root, _, err := setupio.Open(ctx, state, true)
	if err != nil {
		return nil
	}
	defer root.Close()
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(root.FileID().Path(), Name), 16<<10)
	if err != nil || !setupio.Current(ctx, []setupio.IdentityRef{root}) {
		return nil
	}
	var stored []json.RawMessage
	if json.Unmarshal(raw, &stored) != nil || len(stored) > 16 {
		return nil
	}
	var rows []Record
	for _, one := range stored {
		var row Record
		if json.Unmarshal(one, &row) != nil {
			continue
		}
		if row.Binding == nil && len(legacy) != 0 {
			var older map[string]json.RawMessage
			if json.Unmarshal(one, &older) == nil {
				for _, key := range legacy {
					if value, ok := older[key]; ok && json.Unmarshal(value, &row.Binding) != nil {
						row.Binding = nil
					}
				}
			}
		}
		if validRows([]Record{row}) {
			rows = append(rows, row)
		}
	}
	return rows
}

func validRows(rows []Record) bool {
	if len(rows) > 16 {
		return false
	}
	for _, row := range rows {
		if !validBinding(row.Binding) {
			return false
		}
		if row.WatchHealth != nil && (WatchHealthText(row.WatchHealth.Claim) == "" || !chatpresence.RoutingContext.MatchString(row.WatchHealth.Context)) {
			return false
		}
		if !validReceiving(row.Receiving) {
			return false
		}
		if row.PID <= 0 || len(row.ImageSHA256) != 64 {
			return false
		}
		if _, err := hex.DecodeString(row.ImageSHA256); err != nil {
			return false
		}
		if row.Birth != "" {
			if _, err := time.Parse(time.RFC3339Nano, row.Birth); err != nil {
				return false
			}
		}
		switch row.Phase {
		case "started", "stdio_end", "presence_end", "parent_end", "admission_end", "connection_end":
		default:
			return false
		}
		if !validCauseWord(row.Cause) || row.LastLoss != "" && (row.LastLoss == "unproved" || !validCauseWord(row.LastLoss)) {
			return false
		}
		switch row.LastLossGate {
		case "", "source", "canonical":
		default:
			return false
		}
		if row.LastLossStep != "" && !chatpresence.ValidStep(row.LastLossStep) {
			return false
		}
		if row.Losses > 1000000 || row.Readmitted > 1000000 {
			return false
		}
	}
	return true
}

func validCauseWord(word string) bool {
	switch word {
	case "unproved", "completed", "error", "deadline", "cancelled", "eof", "announce_forbidden", "announce_unavailable", "context_changed":
		return true
	}
	if chatpresence.ValidStep(word) {
		return true
	}
	inbox, ok := strings.CutPrefix(word, "inbox_")
	return ok && chatpresence.ValidInboxCause(inbox)
}
