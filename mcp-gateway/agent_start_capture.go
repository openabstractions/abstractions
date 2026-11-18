package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

type agentStartExecution struct {
	ExitCode   int
	ExitKnown  bool
	DurationMS int64
}

// Vendor fields are program-reported metadata. Native inbox ownership supplies
// readiness independently; neither a vendor status nor an exit proves delivery.
type agentStartExitMetadata struct {
	Schema           string            `json:"schema"`
	Provenance       string            `json:"provenance"`
	VendorStatus     string            `json:"vendor_status"`
	VendorError      *bool             `json:"vendor_error,omitempty"`
	VendorDurationMS *uint64           `json:"vendor_duration_ms,omitempty"`
	EstimatedCostUSD string            `json:"estimated_cost_usd,omitempty"`
	Usage            map[string]uint64 `json:"usage,omitempty"`
	ExitCode         *int              `json:"exit_code,omitempty"`
	DurationMS       int64             `json:"duration_ms"`
	StdoutBytes      uint64            `json:"stdout_bytes"`
	StderrBytes      uint64            `json:"stderr_bytes"`
	Truncated        bool              `json:"truncated"`
}

func agentStartMetadata(raw []byte, execution *agentStartExecution, stdout, stderr uint64, truncated bool) agentStartExitMetadata {
	out := agentStartExitMetadata{Schema: "oa.agent.exit@1", Provenance: "program_reported", VendorStatus: "unrecognized", StdoutBytes: stdout, StderrBytes: stderr, Truncated: truncated}
	if execution != nil {
		out.DurationMS = execution.DurationMS
		if execution.ExitKnown {
			code := execution.ExitCode
			out.ExitCode = &code
		}
	}
	if len(raw) > 1<<20 {
		return out
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var fields map[string]any
	if dec.Decode(&fields) != nil || dec.Decode(new(any)) != io.EOF {
		return out
	}
	if fields["type"] != "result" {
		return out
	}
	if status, ok := fields["subtype"].(string); ok {
		switch status {
		case "success", "error", "error_during_execution", "error_max_budget_usd", "error_max_turns", "error_max_structured_output_retries":
			out.VendorStatus = status
		}
	}
	if failed, ok := fields["is_error"].(bool); ok {
		out.VendorError = &failed
	}
	integer := func(value any) (uint64, bool) {
		n, ok := value.(json.Number)
		if !ok {
			return 0, false
		}
		v, err := strconv.ParseUint(string(n), 10, 53)
		return v, err == nil
	}
	if ms, ok := integer(fields["duration_ms"]); ok {
		out.VendorDurationMS = &ms
	}
	if n, ok := fields["total_cost_usd"].(json.Number); ok {
		if v, err := strconv.ParseFloat(string(n), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1000000 {
			out.EstimatedCostUSD = strconv.FormatFloat(v, 'f', 6, 64)
		}
	}
	if usage, ok := fields["usage"].(map[string]any); ok {
		out.Usage = map[string]uint64{}
		for _, key := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
			if n, ok := integer(usage[key]); ok {
				out.Usage[key] = n
			}
		}
	}
	return out
}

// agentStartCaptureBudget bounds the exit capture: its write and the
// read-back that confirms it. The capture runs after the agent's run budget,
// which a run that hit its time limit has spent. The capture has a budget of
// its own for that case. Every wait inside it derives from this deadline.
const agentStartCaptureBudget = 2 * time.Second

func submitAgentStartMetadata(ctx context.Context, metadata agentStartExitMetadata) (string, error) {
	call, cancel := context.WithTimeout(ctx, agentStartCaptureBudget)
	defer cancel()
	machine := receiverStartMachine()
	sink, err := machine.ResolveLoggingSink(call, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "incomplete", err
	}
	attrs, err := agentStartLogAttributes(metadata)
	if err != nil {
		return "incomplete", err
	}
	var correlation [16]byte
	if _, err := rand.Read(correlation[:]); err != nil {
		return "incomplete", err
	}
	attrs["capture_id"] = hex.EncodeToString(correlation[:]) // correlation only, never authority
	program, pathErr := os.Executable()
	reader, readErr := machine.ResolveLoggingReaderV2(call, client.Requirements{Scope: client.ScopeLocal})
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(program)}
	// The read-back follows the runtime's memory ring from its end before the
	// write (LOG-P11): the record is there as soon as the service admits it,
	// whatever the store later persists. A runtime without the ring is
	// followed through its history observer (observer@2).
	baseline := ""
	if pathErr == nil && readErr == nil {
		if page, err := reader.WithContext(call).ReadMemory(target, "end", 64, 65536, false, 0); err == nil && page.Outcome == logwire.HistoryPageOutcomePage {
			baseline = page.Next
		}
	}
	err = sink.WithContext(call).Write(logwire.Record{Schema: 1, Time: logwire.FormatTimestamp(time.Now()), Msg: "Program-reported headless exit", Attrs: attrs,
		Identity: []logwire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}}})
	if err != nil {
		return "incomplete", err
	}
	switch {
	case pathErr != nil || readErr != nil:
	case baseline != "":
		if rememberedAgentStartMetadata(call, reader.WithContext(call), target, baseline, attrs) {
			return "retained", nil
		}
	default:
		observer, err := machine.ResolveLoggingObserverV2(call, client.Requirements{Scope: client.ScopeLocal})
		if err == nil && retainedAgentStartMetadata(call, observer.WithContext(call), target.Program, attrs) {
			return "retained", nil
		}
	}
	// LOG-P5 Write is one-way. Denied/missing/mismatched readback leaves
	// submission incomplete; no new read grant or first-use question is raised.
	return "submitted_unconfirmed", nil
}

// agentStartObserver and agentStartMemory are the generated observer@2 and
// reader@2 calls, bound to the capture's context with WithContext.
type agentStartObserver interface {
	Observe(logwire.ApplicationLogTarget, string, int64, int64, int64) (logwire.ApplicationLogPage, error)
}

type agentStartMemory interface {
	ReadMemory(logwire.ApplicationLogTarget, string, int64, int64, bool, int64) (logwire.ApplicationMemoryPage, error)
}

// agentStartWait is one read's wait_ms: the time ctx has left, less a margin
// for the reply, at most the 30 s a read waits.
func agentStartWait(ctx context.Context) int64 {
	const replyMargin = 200 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		return min(max(time.Until(deadline)-replyMargin, 0).Milliseconds(), 30000)
	}
	return 30000
}

// agentStartRecord reports whether one of records is the exact exit record.
func agentStartRecord(records []logwire.Record, attrs map[string]string) bool {
	for _, record := range records {
		if record.Attrs["capture_id"] == attrs["capture_id"] && record.Attrs["oa_event"] == attrs["oa_event"] && record.Attrs["exit_metadata"] == attrs["exit_metadata"] {
			return true
		}
	}
	return false
}

// rememberedAgentStartMetadata follows the memory ring from cursor until the
// exact record arrives or ctx ends. Each read waits at the ring's end for at
// most the time ctx has left, less a margin for the reply.
func rememberedAgentStartMetadata(ctx context.Context, memory agentStartMemory, target logwire.ApplicationLogTarget, cursor string, attrs map[string]string) bool {
	for pageNumber := 0; pageNumber < 64; pageNumber++ {
		wait := agentStartWait(ctx)
		page, err := memory.ReadMemory(target, cursor, 64, 65536, false, wait)
		if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
			return false
		}
		if agentStartRecord(page.Records, attrs) {
			return true
		}
		cursor = page.Next
		if page.AtEnd && wait == 0 || ctx.Err() != nil {
			return false
		}
	}
	return false
}

// retainedAgentStartMetadata follows the program's history through
// observer@2 from its start until the exact record arrives or ctx ends. At
// the history's end each read waits for the store's own notification for at
// most the time ctx has left.
func retainedAgentStartMetadata(ctx context.Context, observer agentStartObserver, program string, attrs map[string]string) bool {
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
	cursor := ""
	for pageNumber := 0; pageNumber < 16; pageNumber++ {
		wait := agentStartWait(ctx)
		page, err := observer.Observe(target, cursor, 64, 65536, wait)
		if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
			return false
		}
		if agentStartRecord(page.Records, attrs) {
			return true
		}
		cursor = page.Next
		if page.AtEnd && wait == 0 || ctx.Err() != nil {
			return false
		}
	}
	return false
}

func agentStartLogAttributes(metadata agentStartExitMetadata) (map[string]string, error) {
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	return map[string]string{"oa_event": "agent.start.exit", "exit_metadata": string(raw)}, nil
}
