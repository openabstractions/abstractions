package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// An agent asks for the popups of the last hour in one oa_logs_follow call.
// The runtime's log holds 20,000 other records around the popup, more than
// the old forward read's 256 pages reached. The real logging service's view@1
// returns the answer, then the question, with no private value.
func TestLogsFollowRuntimePopupsOfTheLastHour(t *testing.T) {
	sink, err := logstore.OpenTieredFileSink(filepath.Join(t.TempDir(), "records.jsonl"),
		logstore.ResolvedLogsRetention{MaxUse: func(v int64) *int64 { return &v }(256 << 20)}, logstore.TierPolicy{BatchInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ep := listen.Endpoint(fmt.Sprintf("gateway-runtime-log-%d", os.Getpid()))
	if err := listen.CanEver(ep, listen.Program); err != nil {
		sink.Close()
		t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
	}
	host, err := logservice.Listen(ep, sink)
	if err != nil {
		sink.Close()
		t.Fatal(err)
	}
	runtimeProgram := filepath.Join(t.TempDir(), "openabstractions.exe")
	target, err := logstore.PrepareApplicationResource(runtimeProgram)
	if err != nil {
		t.Fatal(err)
	}
	policy := logservice.ApplicationHistoryPolicy{
		Fits: func(*identity.Peer, logservice.ApplicationHistoryQuery) bool { return true },
		Check: func(context.Context, *identity.Peer, logservice.ApplicationHistoryQuery) ([]bool, error) {
			return nil, os.ErrPermission
		},
		RuntimeTargets: func(context.Context) []wire.ApplicationLogResource { return []wire.ApplicationLogResource{target} },
		Runtime:        func(context.Context, *identity.Peer) error { return nil },
	}
	if err := host.EnableApplicationHistoryPolicy(policy); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done; sink.Close() })

	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	emitter := logstore.Emitter{Version: 1, Account: account.Uid, Program: target.Program, Key: target.CapturedFileKey}
	// The runtime writes its own records as serve's runtimeLogWriters does.
	runtimeWriter, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-30 * time.Minute)
	admit := func(i int, msg string, attrs map[string]string) {
		record := logstore.Record{Schema: 1, Time: logstore.At(start.Add(time.Duration(i) * time.Millisecond)), Level: logstore.LevelInfo, Msg: msg, Attrs: attrs}
		if err := runtimeWriter.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	i := 0
	for ; i < 10000; i++ {
		admit(i, "messages.routed", nil)
	}
	admit(i, "asks.popup.shown", map[string]string{"popup.app": "Claude", "question.id": "q1"})
	admit(i+1, "asks.popup.resolved", map[string]string{"question.id": "q1", "answer.private": "the person's note"})
	for i += 2; i < 20002; i++ {
		admit(i, "models.loaded", nil)
	}
	if err := sink.Flush(); err != nil {
		t.Fatal(err)
	}

	in := LogsFollowInput{Runtime: true, Event: "asks.popup", Since: sinceBefore("1h", time.Now()), Limit: 10}
	filter, err := parseLogsFollow(in)
	if err != nil || !recentQuery(in) {
		t.Fatal(err)
	}
	view := wire.NewViewReaderClient(listen.FrameClient{Endpoint: ep, Timeout: 30 * time.Second, MaxFrame: 2 << 20})
	out, err := newestViewRecords(view, runtimeProgram, in, filter)
	if err != nil || out.Outcome != wire.HistoryPageOutcomePage.String() || len(out.Records) != 2 || !out.AtEnd {
		t.Fatalf("%+v %v", out, err)
	}
	first, _ := json.Marshal(out.Records[0])
	second, _ := json.Marshal(out.Records[1])
	if !strings.Contains(string(first), "asks.popup.resolved") || !strings.Contains(string(second), "asks.popup.shown") {
		t.Fatalf("the popup records are not newest first: %s %s", first, second)
	}
	if strings.Contains(string(first)+string(second), "answer.private") {
		t.Fatalf("a private value reached the agent: %s", first)
	}
}
