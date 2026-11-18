package main

import (
	"context"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	inference "github.com/openabstractions/abstraction-inference/go"
	job "github.com/openabstractions/abstraction-job/go"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"

	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The runtime schedules temporary collection from one site, and only the
// scheduled pass, which reads policy and logs every removal, calls the
// collector.
func TestRuntimeJobTmpCollectionIsScheduledOnce(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scheduled := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch target := call.Fun.(type) {
			case *ast.Ident:
				name = target.Name
			case *ast.SelectorExpr:
				name = target.Sel.Name
			}
			switch name {
			case "CollectJobTmp":
				if path != "runtime_tmp_retention.go" {
					t.Errorf("%s calls temporary collection outside the scheduled pass", path)
				}
			case "CollectTmp", "CollectJobPartials", "CollectEndedPartials":
				t.Errorf("%s calls a collector pass outside the scheduled pass", path)
			case "serveRuntimeJobTmp":
				if path != "runtime.go" {
					t.Errorf("%s schedules temporary collection outside the runtime start", path)
				}
				scheduled++
			}
			return true
		})
	}
	if scheduled != 1 {
		t.Fatalf("runtime schedules temporary collection %d times, want 1", scheduled)
	}
}

type tmpPassFixture struct {
	mu       sync.Mutex
	calls    []time.Duration
	removals []acceptanceprovider.TmpRemoval
	ended    func()
}

func (f *tmpPassFixture) CollectJobTmp(_ context.Context, _ time.Time, age time.Duration) ([]acceptanceprovider.TmpRemoval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, age)
	return f.removals, nil
}

func (f *tmpPassFixture) OnJobEnded(ended func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = ended
}

func (f *tmpPassFixture) end() {
	f.mu.Lock()
	ended := f.ended
	f.mu.Unlock()
	if ended != nil {
		ended()
	}
}

func (f *tmpPassFixture) passes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type tmpLogFixture struct {
	mu      sync.Mutex
	records []logstore.Record
}

func (f *tmpLogFixture) Write(r logstore.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, r)
	return nil
}

func tmpConfigFixture() wire.ReadResult {
	return wire.ReadResult{Outcome: wire.ReadOutcomeRead, Entries: []wire.Entry{{Key: "tmp_max_retention", Value: &wire.Value{Kind: wire.ValueKindDuration, DurationMs: 864000000}, Origin: wire.KeyOrigin{Location: wire.LocationUser}}}}
}

func TestRuntimeJobTmpPolicyFailureNeverCallsCollector(t *testing.T) {
	for _, name := range []string{"read-error", "outcome", "refused", "refusal", "count", "key", "nil", "zero", "negative", "wrong-kind", "overflow"} {
		t.Run(name, func(t *testing.T) {
			answer := tmpConfigFixture()
			var readErr error
			switch name {
			case "read-error":
				readErr = errors.New("fixture unavailable")
			case "outcome":
				answer.Outcome = wire.ReadOutcomeUnavailable
			case "refused":
				answer.Refused = []wire.KeyRefusal{{Key: "tmp_max_retention"}}
			case "refusal":
				answer.Refusal = &rightswire.RefusalDetail{}
			case "count":
				answer.Entries = append(answer.Entries, answer.Entries[0])
			case "key":
				answer.Entries[0].Key = "other"
			case "nil":
				answer.Entries[0].Value = nil
			case "zero":
				answer.Entries[0].Value.DurationMs = 0
			case "negative":
				answer.Entries[0].Value.DurationMs = -1
			case "wrong-kind":
				answer.Entries[0].Value.Kind = wire.ValueKindText
			case "overflow":
				answer.Entries[0].Value.DurationMs = 1<<63 - 1
			}
			collector := &tmpPassFixture{}
			err := collectRuntimeJobTmpWith(context.Background(), time.Now(), collector, &tmpLogFixture{}, func(context.Context, []string) (wire.ReadResult, error) { return answer, readErr })
			if err == nil || len(collector.calls) != 0 {
				t.Fatal(err, collector.calls)
			}
		})
	}
}

func TestRuntimeJobTmpMissingLogSinkNeverCallsCollector(t *testing.T) {
	collector := &tmpPassFixture{}
	err := collectRuntimeJobTmpWith(context.Background(), time.Now(), collector, nil, func(context.Context, []string) (wire.ReadResult, error) {
		return tmpConfigFixture(), nil
	})
	if err == nil || len(collector.calls) != 0 {
		t.Fatal(err, collector.calls)
	}
}

func TestRuntimeJobTmpReadsEveryPassAndLogsOneLinePerPass(t *testing.T) {
	collector := &tmpPassFixture{removals: []acceptanceprovider.TmpRemoval{{OperationID: "fixture", Name: "work/fixture", Bytes: 5}, {OperationID: "done", Name: "results/done", Bytes: 7}, {OperationID: "done", Journal: true}}}
	sink := &tmpLogFixture{}
	reads := 0
	read := func(_ context.Context, keys []string) (wire.ReadResult, error) {
		if !reflect.DeepEqual(keys, []string{"tmp_max_retention"}) {
			t.Fatal(keys)
		}
		reads++
		answer := tmpConfigFixture()
		answer.Entries[0].Value.DurationMs = int64(reads) * int64(36*time.Hour/time.Millisecond)
		return answer, nil
	}
	if err := collectRuntimeJobTmpWith(context.Background(), time.Now(), collector, sink, read); err != nil {
		t.Fatal(err)
	}
	collector.removals = nil
	if err := collectRuntimeJobTmpWith(context.Background(), time.Now(), collector, sink, read); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(collector.calls, []time.Duration{36 * time.Hour, 72 * time.Hour}) || reads != 2 || len(sink.records) != 2 {
		t.Fatal(collector.calls, reads, sink.records)
	}
	r := sink.records[0]
	if r.Msg != "abstraction.storage/retention.pass" || r.Attrs["level"] != "user" || r.Attrs["bytes"] != "12" || r.Attrs["results"] != "1" || r.Attrs["partials"] != "1" || r.Attrs["journals"] != "1" || r.Attrs["names"] != "work/fixture results/done" || r.Attrs["grace"] != (36*time.Hour).String() {
		t.Fatal(r)
	}
	if r = sink.records[1]; r.Attrs["bytes"] != "0" || r.Attrs["names"] != "" {
		t.Fatal(r)
	}
}

// A tmp_max_retention below a day still gives every pass a day of grace.
func TestRuntimeJobTmpAgeNeverBelowOneDay(t *testing.T) {
	for _, ms := range []int64{1, 1000, int64(time.Hour / time.Millisecond), int64((24*time.Hour - time.Millisecond) / time.Millisecond)} {
		collector := &tmpPassFixture{}
		read := func(context.Context, []string) (wire.ReadResult, error) {
			answer := tmpConfigFixture()
			answer.Entries[0].Value.DurationMs = ms
			return answer, nil
		}
		if err := collectRuntimeJobTmpWith(context.Background(), time.Now(), collector, &tmpLogFixture{}, read); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(collector.calls, []time.Duration{24 * time.Hour}) {
			t.Fatalf("%d ms: %v", ms, collector.calls)
		}
	}
}

// The schedule runs no pass at start. It runs one after each ended operation
// and one when the daily retention time comes, reports a failed pass and
// keeps going, and stops with its context.
func TestRuntimeJobTmpPassesWhenWorkEndsAndDailyButNotAtStart(t *testing.T) {
	collector := &tmpPassFixture{}
	var mu sync.Mutex
	var reported []error
	reads := 0
	read := func(context.Context, []string) (wire.ReadResult, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads == 2 {
			return wire.ReadResult{}, errors.New("fixture policy unavailable")
		}
		return tmpConfigFixture(), nil
	}
	// Each wait of the schedule asks for its daily timer here, so the test
	// knows the schedule is waiting and how many passes ran before it.
	type wait struct {
		passes int
		at     time.Duration
		fire   chan time.Time
	}
	waits := make(chan wait)
	after := func(d time.Duration) <-chan time.Time {
		w := wait{passes: collector.passes(), at: d, fire: make(chan time.Time, 1)}
		select {
		case waits <- w:
		case <-t.Context().Done():
		}
		return w.fire
	}
	next := func() wait {
		select {
		case w := <-waits:
			return w
		case <-t.Context().Done():
			t.Fatal("the schedule did not wait")
			return wait{}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := scheduleRuntimeJobTmp(ctx, time.Now, after, collector, &tmpLogFixture{}, read, func(err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, err)
	})
	first := next()
	if first.passes != 0 {
		t.Fatalf("%d passes ran at start", first.passes)
	}
	if first.at != minimumTmpGrace {
		t.Fatalf("the retention pass waits %s, want %s", first.at, minimumTmpGrace)
	}
	collector.end()
	second := next()
	second.fire <- time.Now()
	third := next()
	cancel()
	done()
	mu.Lock()
	defer mu.Unlock()
	if reads != 2 || third.passes != 1 || collector.passes() != 1 || len(reported) != 1 {
		t.Fatalf("reads %d passes %d reported %v", reads, collector.passes(), reported)
	}
	if collector.ended != nil {
		t.Fatal("schedule left its ended function behind")
	}
}

type tmpNamerBase struct{ acceptanceprovider.Executor }

func (tmpNamerBase) OperationTmpNames(r *job.Record) (string, string, error) {
	return "results/" + r.ID, "work/" + r.ID, nil
}

// The runtime's inference wrapper passes the download kind's names through
// and names nothing for an inference job or a base without names.
func TestRuntimeInferenceExecutorNamesOnlyBaseTmpFiles(t *testing.T) {
	named := &runtimeInferenceJobExecutor{base: tmpNamerBase{}}
	if result, partial, err := named.OperationTmpNames(&job.Record{ID: "op", Kind: "download"}); err != nil || result != "results/op" || partial != "work/op" {
		t.Fatal(result, partial, err)
	}
	if _, _, err := named.OperationTmpNames(&job.Record{ID: "op", Kind: inference.InferenceJobKind}); !errors.Is(err, acceptanceprovider.ErrResultNotNamed) {
		t.Fatal(err)
	}
	unnamed := &runtimeInferenceJobExecutor{base: nil}
	if _, _, err := unnamed.OperationTmpNames(&job.Record{ID: "op", Kind: "download"}); !errors.Is(err, acceptanceprovider.ErrResultNotNamed) {
		t.Fatal(err)
	}
}
