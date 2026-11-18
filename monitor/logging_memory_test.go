package main

import (
	"context"
	"encoding/json"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// With the runtime's store at its WARN default, the Panel's log view still
// shows INFO records: as the person's viewer holding its whole-history
// installation rule, it reads every application's memory-only records through
// reader@2 ReadMemory, merged into the retained page and into following, with
// nothing shown twice.
func TestPanelLoggingShowsMemoryOnlyRecordsAtTheWarnDefault(t *testing.T) {
	own(t)
	root := t.TempDir()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(root, "rights.json"), []string{host.LogHistoryAction}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := logstore.OpenTieredFileSink(filepath.Join(root, "logging", "records.jsonl"), logstore.ResolvedLogsRetention{}, logstore.TierPolicy{
		BatchInterval: 20 * time.Millisecond, Report: func(err error) { t.Errorf("store: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	// The Panel holds the whole-history rule by installation; the test grants
	// it to this program once its subject is known.
	subjects := make(chan rwire.Subject, 64)
	legacy := host.HistoryPolicyFromRights(policy)
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.Sink = sink
		o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(policy)
		// The runtime names the Panel as the person's log viewer
		// (serve's panelLogReads); this test program is the Panel.
		o.LogApplicationHistoryPolicy.Person = legacy
		o.LogHistoryPolicy = func(ctx context.Context, peer *identity.Peer) error {
			if subject, err := enforce.SubjectFromPeer(peer); err == nil {
				select {
				case subjects <- subject:
				default:
				}
			}
			return legacy(ctx, peer)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal}); err == nil {
		_, _ = reader.WithContext(ctx).Read("", 1, 65536)
	}
	var subject rwire.Subject
	select {
	case subject = <-subjects:
	case <-ctx.Done():
		t.Fatal("the whole-history policy was never asked")
	}
	if err := policy.Set(subject, host.LogHistoryAction, host.LogHistoryResource, true); err != nil {
		t.Fatal(err)
	}
	writer, err := panelMachine().ResolveLoggingSink(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WithContext(ctx).Write(logRecord(int64(logwire.LevelWarn), "kept warning", nil)); err != nil {
		t.Fatal(err)
	}
	if err := writer.WithContext(ctx).Write(logRecord(int64(logwire.LevelInfo), "memory info", nil)); err != nil {
		t.Fatal(err)
	}
	h := newTestPanel(t).handler("test-key")
	read := func(query url.Values) logView {
		t.Helper()
		r := panelRequest(t, h, "/logging?"+query.Encode(), nil)
		if r.Code != 200 {
			t.Fatalf("/logging?%s: %d %s", query.Encode(), r.Code, r.Body.String())
		}
		var view logView
		if err := json.Unmarshal(r.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	var view logView
	counts := map[string]int{}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		view = read(url.Values{"count": {"200"}})
		counts = map[string]int{}
		for _, record := range view.Records {
			counts[record.Message]++
			if record.Message == "memory info" && !record.Memory || record.Message == "kept warning" && record.Memory {
				t.Fatalf("record's source: %+v", record)
			}
		}
		if counts["kept warning"] == 1 && counts["memory info"] == 1 {
			break
		}
	}
	if counts["kept warning"] != 1 || counts["memory info"] != 1 || view.MemoryNext == "" || !view.AtEnd {
		t.Fatalf("Panel page at the WARN default: %v %+v", counts, view)
	}
	// Following returns an INFO record written during the wait, once.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = writer.WithContext(ctx).Write(logRecord(int64(logwire.LevelInfo), "followed info", nil))
	}()
	followed := map[string]int{}
	next, memoryNext := view.Next, view.MemoryNext
	for deadline := time.Now().Add(10 * time.Second); followed["followed info"] == 0 && time.Now().Before(deadline); {
		page := read(url.Values{"follow": {"1"}, "wait": {"3000"}, "cursor": {next}, "memory": {memoryNext}})
		for _, record := range page.Records {
			followed[record.Message]++
		}
		next = page.Next
		if page.MemoryNext != "" {
			memoryNext = page.MemoryNext
		}
	}
	if followed["followed info"] != 1 || followed["memory info"] != 0 || followed["kept warning"] != 0 {
		t.Fatalf("following: %v", followed)
	}
}

// logRecord is one record as a writer sends it to sink@1, with the writer's
// unverified self claim.
func logRecord(level int64, msg string, attrs map[string]string) logwire.Record {
	return logwire.Record{Schema: 1, Time: logwire.FormatTimestamp(time.Now()), Level: level, Msg: msg, Attrs: attrs,
		Identity: []logwire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}}}
}
