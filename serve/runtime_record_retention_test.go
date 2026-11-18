package main

import (
	"context"
	"encoding/json"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
)

// retentionSeed writes one message store the way the store leaves it after
// months of use: settled tombstones, one still owed a delivery report, a
// recent one, a live record, expiry pages and lock files.
type retentionSeed struct {
	dir string
	t   *testing.T
}

func (s retentionSeed) write(rel string, value any) string {
	s.t.Helper()
	path := filepath.Join(s.dir, rel)
	raw, err := json.Marshal(value)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := cas.Write(path, nil, raw); err != nil {
		s.t.Fatal(err)
	}
	return path
}

func (s retentionSeed) age(rel string, by time.Duration) string {
	s.t.Helper()
	path := filepath.Join(s.dir, rel)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	at := time.Now().Add(-by)
	if err := os.Chtimes(path, at, at); err != nil {
		s.t.Fatal(err)
	}
	return path
}

func retentionKey(c byte) string   { return strings.Repeat(string(c), 64) }
func retentionToken(c byte) string { return strings.Repeat(string(c), 48) }

func retentionTombstone(key, token, id string, expired time.Time, reported bool) messageExpiredRecord {
	return messageExpiredRecord{Profile: "messages-expired@1", Pair: retentionKey('f'), Token: token, ID: id, ContextID: id,
		AcceptedAt: expired.Add(-time.Hour).UnixMilli(), ExpiresUnixMs: expired.UnixMilli(),
		Delivery: &messageDeliveryState{State: msg.DeliveryUndelivered, Reason: msg.UndeliveredReasonExpired, At: expired.UnixMilli(), Reported: reported}}
}

func retentionPresent(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
		// Windows can deny a file whose removal is under way: it is still
		// there, and the next look sees it go.
		return true
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// TestRuntimeStartCollectsExpiredMessageRecordsAndKeepsLiveOnes starts the
// real runtime on a test home whose message store holds expired and live
// records. The runtime's own retention pass removes the settled expired
// record with its side files and locks, the unreached expiry page, a stale
// lock and killed writers' staged files in the message and job stores. It
// keeps a recent tombstone, one still owed a delivery report, one a reachable
// expiry page lists unsettled, a live record and a held lock.
func TestRuntimeStartCollectsExpiredMessageRecordsAndKeepsLiveOnes(t *testing.T) {
	skipWithoutScreenSession(t)
	options, _ := isolatedRuntime(t)
	store, err := openMessageStore(options.stateDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	seed := retentionSeed{dir: store.dir, t: t}
	now := time.Now()
	old, recent := now.Add(-30*24*time.Hour), now.Add(-24*time.Hour)

	// Removed: a settled tombstone past expiry, a week and tmp_max_retention.
	gone := []string{
		seed.write("keys/"+retentionKey('1')+".json", retentionTombstone(retentionKey('1'), retentionToken('a'), "app-1-x", old, true)),
		seed.write("states/"+retentionKey('1')+"-"+retentionToken('a')+".json", map[string]string{"Profile": "messages-state@1"}),
		seed.write("ids/"+messageDigest("app-1-x")+".json", messageIDPointer{Profile: "messages-id@1", ID: "app-1-x", Key: retentionKey('1'), Token: retentionToken('a'), ExpiresUnixMs: old.UnixMilli()}),
		seed.age("keys/"+retentionKey('1')+".json.lock", 40*24*time.Hour),
		seed.age("states/"+retentionKey('1')+"-"+retentionToken('a')+"-wake.json.lock", 40*24*time.Hour),
		seed.age("keys/"+retentionKey('1')+".json.ab12CD_9.tmp", 40*24*time.Hour),
	}
	// An expiry page the chain no longer reaches, every entry settled.
	consumed := retentionToken('0')[:48]
	gone = append(gone, seed.write("expiry/"+consumed+".json", messageExpiryPage{Profile: "messages-expiry-page@1", Entries: []messagePointer{
		{Key: retentionKey('1'), Token: retentionToken('a'), ID: "app-1-x", AcceptedAt: old.Add(-time.Hour).UnixMilli(), ExpiresUnixMs: old.UnixMilli(), Expired: true},
	}}))

	// Kept: recent, unreported, listed unsettled, live.
	reachable := retentionToken('9')
	seed.write("expiry/head.json", messageExpiryHead{Profile: "messages-expiry-head@1", First: reachable, Last: reachable, Page: reachable})
	seed.write("expiry/"+reachable+".json", messageExpiryPage{Profile: "messages-expiry-page@1", Entries: []messagePointer{
		// A future expiry keeps the store's own progress tick from settling
		// the entry before the pass reads the chain.
		{Key: retentionKey('5'), Token: retentionToken('e'), ID: "app-5-x", AcceptedAt: now.Add(-time.Hour).UnixMilli(), ExpiresUnixMs: now.Add(time.Hour).UnixMilli()},
	}})
	kept := []string{
		seed.write("keys/"+retentionKey('2')+".json", retentionTombstone(retentionKey('2'), retentionToken('b'), "app-2-x", recent, true)),
		seed.write("keys/"+retentionKey('3')+".json", retentionTombstone(retentionKey('3'), retentionToken('c'), "app-3-x", old, false)),
		seed.write("keys/"+retentionKey('4')+".json", map[string]any{"Profile": "messages-record@1", "Token": retentionToken('d'), "ExpiresAt": now.Add(time.Hour).UnixMilli()}),
		seed.write("keys/"+retentionKey('5')+".json", retentionTombstone(retentionKey('5'), retentionToken('e'), "app-5-x", old, true)),
		filepath.Join(store.dir, "expiry", reachable+".json"),
		filepath.Join(store.dir, "expiry", "head.json"),
	}
	// A lock whose record is gone goes; a held one stays.
	gone = append(gone, seed.age("states/"+retentionKey('6')+"-"+retentionToken('f')+".json.lock", 40*24*time.Hour))
	heldRecord := filepath.Join(store.dir, "states", retentionKey('7')+"-"+retentionToken('f')+".json")
	release, err := cas.LockContext(context.Background(), heldRecord, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	kept = append(kept, seed.age("states/"+retentionKey('7')+"-"+retentionToken('f')+".json.lock", 40*24*time.Hour))

	savedFirst, savedInterval := runtimeRecordFirstPass, runtimeRecordInterval
	runtimeRecordFirstPass, runtimeRecordInterval = 0, 3*time.Second
	t.Cleanup(func() { runtimeRecordFirstPass, runtimeRecordInterval = savedFirst, savedInterval })

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	// The job store exists once the runtime opened it; a killed writer's
	// staged record there goes on a later pass.
	jobs := filepath.Join(modelplace.JobStoreIn(options.stateDir), "jobs")
	if err := os.MkdirAll(jobs, 0o700); err != nil {
		t.Fatal(err)
	}
	jobStaged := filepath.Join(jobs, "0123456789abcdef.json.77x.tmp")
	jobRecord := filepath.Join(jobs, "0123456789abcdef.json")
	if err := os.WriteFile(jobRecord, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobStaged, []byte(`{"partial"`), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(jobStaged, at, at); err != nil {
		t.Fatal(err)
	}
	gone = append(gone, jobStaged)
	kept = append(kept, jobRecord)

	deadline := time.Now().Add(runtimeWait)
	for {
		remaining := 0
		for _, path := range gone {
			if retentionPresent(t, path) {
				remaining++
			}
		}
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			for _, path := range gone {
				if retentionPresent(t, path) {
					t.Errorf("retention kept %s", path)
				}
			}
			t.FailNow()
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, path := range kept {
		// A record that stays reads without error.
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("retention removed %s: %v", path, err)
		}
	}
}

// A tombstone whose state file the pass cannot remove stays, with that state
// file: recovery would rebuild a removed record from it. Once the state file
// is free, both go.
func TestMessageRetentionKeepsARecordWhileItsStateFileIsHeld(t *testing.T) {
	saved := recordLockWait
	recordLockWait = 200 * time.Millisecond
	t.Cleanup(func() { recordLockWait = saved })
	store, err := openMessageStore(privateTestState(t), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	seed := retentionSeed{dir: store.dir, t: t}
	old := time.Now().Add(-30 * 24 * time.Hour)
	record := seed.write("keys/"+retentionKey('1')+".json", retentionTombstone(retentionKey('1'), retentionToken('a'), "app-1-x", old, true))
	state := seed.write("states/"+retentionKey('1')+"-"+retentionToken('a')+".json", map[string]string{"Profile": "messages-state@1"})
	release, err := cas.LockContext(context.Background(), state, false)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := store.collectRetained(context.Background(), time.Now(), 10*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range removed {
		if r.Kind == "message" {
			t.Fatalf("the pass removed a record whose state file it could not remove: %+v", r)
		}
	}
	if !retentionPresent(t, record) || !retentionPresent(t, state) {
		t.Fatal("record or state file removed while the state file was held")
	}
	release()
	if _, err := store.collectRetained(context.Background(), time.Now(), 10*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if retentionPresent(t, record) || retentionPresent(t, state) {
		t.Fatal("a free settled tombstone and its state file stayed")
	}
}

type recordPassFixture struct {
	mu    sync.Mutex
	calls []time.Duration
	found []recordRemoval
}

func (f *recordPassFixture) collectRetained(_ context.Context, _ time.Time, grace time.Duration) ([]recordRemoval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, grace)
	return f.found, nil
}

type recordSink struct {
	mu      sync.Mutex
	records []logstore.Record
}

func (s *recordSink) Write(r logstore.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, r)
	return nil
}

func (s *recordSink) Close() error { return nil }

func TestRuntimeRecordRetentionRemovesNothingWithoutPolicy(t *testing.T) {
	for name, read := range map[string]func(context.Context, []string) (wire.ReadResult, error){
		"unreadable": func(context.Context, []string) (wire.ReadResult, error) {
			return wire.ReadResult{}, errors.New("config down")
		},
		"unavailable": func(context.Context, []string) (wire.ReadResult, error) {
			return wire.ReadResult{Outcome: wire.ReadOutcomeUnavailable}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := &recordPassFixture{}
			if err := collectRuntimeRecordsWith(context.Background(), time.Now(), fixture, "", &recordSink{}, read); err == nil {
				t.Fatal("a pass without policy succeeded")
			}
			if len(fixture.calls) != 0 {
				t.Fatalf("the message store was collected without policy: %v", fixture.calls)
			}
		})
	}
	fixture := &recordPassFixture{}
	if err := collectRuntimeRecordsWith(context.Background(), time.Now(), fixture, "", nil, tmpRetentionRead(10*24*time.Hour)); err == nil || len(fixture.calls) != 0 {
		t.Fatalf("a pass without a log sink ran: %v %v", err, fixture.calls)
	}
}

func TestRuntimeRecordRetentionLogsEachRemovalWithPolicy(t *testing.T) {
	fixture := &recordPassFixture{found: []recordRemoval{{Kind: "message", Key: retentionKey('1'), Name: "keys/x.json"}, {Kind: "lock", Key: "y.json", Name: "states/y.json.lock"}}}
	sink := &recordSink{}
	if err := collectRuntimeRecordsWith(context.Background(), time.Now(), fixture, "", sink, tmpRetentionRead(3*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(fixture.calls) != 1 || fixture.calls[0] != 3*24*time.Hour {
		t.Fatalf("grace %v, want the policy's 72h once", fixture.calls)
	}
	if len(sink.records) != 2 {
		t.Fatalf("%d log records, want one per removal", len(sink.records))
	}
	for i, r := range sink.records {
		if r.Msg != "abstraction.storage/retention.removed" || r.Attrs["class"] != "tmp" || r.Attrs["key"] != fixture.found[i].Key || r.Attrs["level"] == "" || r.Attrs["kind"] != fixture.found[i].Kind {
			t.Fatalf("record %d: %+v", i, r)
		}
	}
}

// tmpRetentionRead answers tmp_max_retention as the config service does.
func tmpRetentionRead(d time.Duration) func(context.Context, []string) (wire.ReadResult, error) {
	return func(context.Context, []string) (wire.ReadResult, error) {
		return wire.ReadResult{Outcome: wire.ReadOutcomeRead, Entries: []wire.Entry{{Key: "tmp_max_retention", Value: &wire.Value{Kind: wire.ValueKindDuration, DurationMs: d.Milliseconds()}, Origin: wire.KeyOrigin{Location: wire.LocationUser}}}}, nil
	}
}
