package wake

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

func TestAgentStartExitLogOmitsPeerAnswerAndSecrets(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"session_id":"11111111-1111-4111-8111-111111111111","configDirectory":"PRIVATE_CONFIG_DIRECTORY","result":"PRIVATE_PEER_ANSWER","prompt":"PRIVATE_PROMPT","access_token":"PRIVATE_AUTH_TOKEN","tool_result":"PRIVATE_TOOL_BODY","duration_ms":123,"total_cost_usd":0.15,"usage":{"input_tokens":3,"output_tokens":5,"api_key":"PRIVATE_API_KEY"}}`)
	metadata := Exit(raw, &Execution{ExitCode: 0, ExitKnown: true, DurationMS: 140}, uint64(len(raw)), 12, false)
	attrs, err := logAttributes(metadata)
	if err != nil {
		t.Fatal(err)
	}
	record := logwire.Record{Schema: 1, Time: "2026-10-29T00:00:00.000000Z", Level: 0, Msg: "Program-reported headless exit", Attrs: attrs}
	encoded := string(logwire.Encode(&record))
	for _, secret := range []string{"11111111-1111-4111-8111-111111111111", "PRIVATE_CONFIG_DIRECTORY", "PRIVATE_PEER_ANSWER", "PRIVATE_PROMPT", "PRIVATE_AUTH_TOKEN", "PRIVATE_TOOL_BODY", "PRIVATE_API_KEY"} {
		if strings.Contains(encoded, secret) {
			t.Fatal("private text entered LogEntry", secret)
		}
	}
	if metadata.VendorStatus != "success" || metadata.Usage["input_tokens"] != 3 || metadata.Usage["output_tokens"] != 5 || metadata.EstimatedCostUSD != "0.150000" || metadata.ExitCode == nil || metadata.StderrBytes != 12 {
		t.Fatal(metadata)
	}
	for _, bad := range []string{`{"type":"result","subtype":"PRIVATE_STATUS","usage":{"input_tokens":"PRIVATE_TOKEN"}}`, `{"type":"result","usage":{"input_tokens":-1},"total_cost_usd":1e300}`, `PRIVATE_RAW_BODY`} {
		projected := Exit([]byte(bad), nil, 5, 6, true)
		data, _ := json.Marshal(projected)
		if strings.Contains(string(data), "PRIVATE_") || projected.VendorStatus != "unrecognized" {
			t.Fatal(string(data))
		}
	}
}

type observerFunc func(logwire.ApplicationLogTarget, string, int64, int64, int64) (logwire.ApplicationLogPage, error)

func (f observerFunc) Observe(target logwire.ApplicationLogTarget, cursor string, records, bytes, waitMS int64) (logwire.ApplicationLogPage, error) {
	return f(target, cursor, records, bytes, waitMS)
}

func TestAgentStartRetentionRequiresExactNativeTargetAndEvent(t *testing.T) {
	attrs := map[string]string{"capture_id": "non-authoritative-correlation", "oa_event": "agent.start.exit", "exit_metadata": "safe-metadata"}
	program := filepath.Join(t.TempDir(), "kept-helper.exe")
	for _, variant := range []string{"exact", "denied", "mismatch"} {
		t.Run(variant, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := observerFunc(func(target logwire.ApplicationLogTarget, _ string, records, bytes, waitMS int64) (logwire.ApplicationLogPage, error) {
				if target.Selection != logwire.ApplicationLogSelectionOneApp || target.Program != program || records != 64 || bytes != 65536 {
					t.Fatal("widened native log read", target)
				}
				if waitMS <= 0 || waitMS > 30000 {
					t.Fatal("a read that does not wait on the observer", waitMS)
				}
				if variant == "denied" {
					return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomeForbidden}, nil
				}
				copyAttrs := map[string]string{}
				for k, v := range attrs {
					copyAttrs[k] = v
				}
				if variant == "mismatch" {
					copyAttrs["exit_metadata"] = "other-event"
					cancel()
				}
				return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Records: []logwire.Record{{Attrs: copyAttrs}}, AtEnd: true, Next: "opaque-cursor"}, nil
			})
			if found := retained(ctx, reader, program, attrs); found != (variant == "exact") {
				t.Fatal(variant, found)
			}
		})
	}
}

// A runtime without the memory ring confirms the exit
// record through observer@2. The read at the history's end waits there for
// the record, with a wait derived from the capture's deadline: one read for
// the history and one for the record's arrival.
func TestAgentStartRetentionWaitsOnTheObserver(t *testing.T) {
	attrs := map[string]string{"capture_id": "c", "oa_event": "agent.start.exit", "exit_metadata": "m"}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(CaptureBudget))
	defer cancel()
	var cursors []string
	var waits []int64
	observer := observerFunc(func(_ logwire.ApplicationLogTarget, cursor string, _, _, waitMS int64) (logwire.ApplicationLogPage, error) {
		cursors, waits = append(cursors, cursor), append(waits, waitMS)
		if cursor == "" {
			return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Records: []logwire.Record{{Attrs: map[string]string{"oa_event": "other"}}}, AtEnd: true, Next: "end"}, nil
		}
		return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Records: []logwire.Record{{Attrs: attrs}}, AtEnd: true, Next: "after"}, nil
	})
	if !retained(ctx, observer, "program", attrs) {
		t.Fatal("the record was not confirmed")
	}
	if len(cursors) != 2 || cursors[1] != "end" {
		t.Fatalf("reads after %q", cursors)
	}
	for _, wait := range waits {
		if wait <= 0 || time.Duration(wait)*time.Millisecond > CaptureBudget {
			t.Fatalf("waits %v outside the capture's deadline", waits)
		}
	}
}
