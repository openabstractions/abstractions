package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	job "github.com/openabstractions/abstraction-job/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	router "github.com/openabstractions/abstraction-router/go"
)

// Installation writes the rules leases need: holding the card and the wake.
// Asking a lease back needs no rule (RES-L3); nothing gets a yield rule.
func TestInstallationWritesTheLeaseRules(t *testing.T) {
	rules := resourceRules()
	want := map[string]string{
		resourceservice.ActionHold + " " + instrument.Card0:              "the card",
		resourceservice.ActionHold + " " + resourceservice.ResourceAwake: "the wake",
	}
	for _, rule := range rules {
		delete(want, rule.Action+" "+rule.Resource)
		if rule.Action == resourceservice.ActionYield {
			t.Fatalf("installation writes a yield rule %+v", rule)
		}
	}
	if len(want) != 0 || len(rules) != 2 {
		t.Fatalf("installation writes %+v; missing %v", rules, want)
	}
}

// The newest request gets the memory: the runtime's own lease book
// (leaseBookOptions over the runtime's rights) asks the least recently used
// idle lease back, and a person's stored deny of abstraction.resource/yield
// on that app is read, logged once and never applied. Apps A and C hold
// equal models with no request running; C loaded first, then A, then C
// answered a request. B's load fits only if one of them leaves: A is asked
// and yields, C stays, and A's next request loads its model again. The
// rights store is byte for byte the same afterwards.
func TestTheNewestRequestTakesTheLeastRecentlyUsedIdleModel(t *testing.T) {
	const gib = int64(1) << 30
	dir := t.TempDir()
	app := func(name string) resourceservice.Subject {
		return resourceservice.Subject{Program: filepath.Join(dir, name+".exe"), Account: "S-1-5-21-7-1001"}
	}
	a, b, c := app("appa"), app("appb"), app("appc")
	state := t.TempDir()
	rights := testRights(t, state)
	if err := rights.policy.RegisterAction(resourceservice.ActionYield); err != nil {
		t.Fatal(err)
	}
	if err := rights.policy.Set(rights.self(), resourceservice.ActionYield, a.Program, false); err != nil {
		t.Fatal(err)
	}
	rightsBefore := filesUnder(t, state, "resources")
	in := instrument.NewFixed()
	var mu sync.Mutex
	samples := map[string]instrument.Sample{}
	measure := func() {
		mu.Lock()
		defer mu.Unlock()
		var rows []instrument.Sample
		for _, sample := range samples {
			rows = append(rows, sample)
		}
		in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib, Samples: rows})
	}
	measure()
	composed := &runtimeResources{table: resourceservice.NewTable(in, nil, time.Nanosecond), path: filepath.Join(state, "resources")}
	if err := os.MkdirAll(composed.path, 0o700); err != nil {
		t.Fatal(err)
	}
	options := leaseBookOptions(composed, nil, rights, job.Platform)
	// Holding is not under test; asking back is the production path.
	options.Hold = func(context.Context, *identity.Peer, string, string) error { return nil }
	options.Standing = func(context.Context, resourceservice.Subject, string, string) error { return nil }
	options.KeepSystemAwake = nil
	book, err := resourceservice.OpenBook(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var asked sync.Map
	load := func(holder resourceservice.Subject, wait int64) rwire.AcquireResult {
		out := book.Acquire(ctx, holder, &identity.Peer{}, instrument.Card0, 20*gib, wait)
		if out.Lease == nil {
			return out
		}
		mu.Lock()
		samples[holder.Program] = instrument.Sample{PID: len(samples) + 11, Program: holder.Program, Account: holder.Account, Amount: 20 * gib}
		mu.Unlock()
		measure()
		lease := out.Lease.ID
		go func() {
			var page rwire.YieldPage
			for cursor := ""; len(page.Requests) == 0; cursor = page.Next {
				var err error
				if page, err = book.Observe(ctx, holder, cursor, resourceservice.MaxObserveWait.Milliseconds()); err != nil {
					return
				}
			}
			asked.Store(holder.Program, true)
			mu.Lock()
			delete(samples, holder.Program)
			mu.Unlock()
			measure()
			book.Answer(holder, page.Requests[0].ID, rwire.YieldAnswerYielded, "")
			book.Release(holder, lease)
		}()
		return out
	}
	var cID string
	for _, holder := range []resourceservice.Subject{c, a} {
		out := load(holder, 0)
		if out.Lease == nil {
			t.Fatalf("%s: %s", holder.Program, out.Outcome)
		}
		if holder == c {
			cID = out.Lease.ID
		}
		time.Sleep(time.Millisecond) // the leases' since differ
	}
	if change := book.RenewUsed(t.Context(), c, cID); !change.Applied {
		t.Fatal("C's request did not mark its lease used")
	}
	out := load(b, resourceservice.MaxAcquireWait.Milliseconds())
	_, askedA := asked.Load(a.Program)
	_, askedC := asked.Load(c.Program)
	if out.Lease == nil || !askedA || askedC || len(out.Asked) != 1 || out.Asked[0].Holder != a.Program || out.Asked[0].Answer != resourceservice.AnswerYielded {
		t.Fatalf("B's load: %s, asked A=%v C=%v, records %+v", out.Outcome, askedA, askedC, out.Asked)
	}
	if again := load(a, resourceservice.MaxAcquireWait.Milliseconds()); again.Lease == nil {
		t.Fatalf("A's next request: %s, records %+v", again.Outcome, again.Asked)
	}
	if after := filesUnder(t, state, "resources"); !maps.Equal(rightsBefore, after) {
		t.Fatal("the rights store changed")
	}
	raw, err := os.ReadFile(filepath.Join(composed.path, retiredKeepFile))
	if err != nil || string(raw) != `[`+strconv.Quote(a.Program)+`]` {
		t.Fatalf("the retired keep rule record reads %s, %v", raw, err)
	}
}

// filesUnder is every file below root but the folder skip, by its contents.
func filesUnder(t *testing.T, root, skip string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == skip {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		out[path] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Without a state directory there is no lease book: a lease that does not
// survive a restart is not a lease, and the table is served read-only.
func TestARuntimeWithoutDurableStateServesTheTableAlone(t *testing.T) {
	composed := composeResources("", router.New(), nil, nil, func(error) {})
	if composed.table == nil {
		t.Fatal("no table")
	}
	if composed.book != nil {
		t.Fatal("a runtime with nowhere to keep leases opened a lease book")
	}
}

// With one, the book lives beside the table and writes its records to the
// runtime's own log, and a runtime with no rights policy grants nothing: an
// absent policy is never permission. The lease audit files an earlier version
// left are removed at start, and no new one is written.
func TestTheLeaseBookLivesInTheRuntimeState(t *testing.T) {
	state := t.TempDir()
	folder := filepath.Join(state, "resources")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range legacyLeaseAudits {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(`{"event":"ask"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var reported []error
	logs := &leaseRecords{}
	composed := composeResources(state, router.New(), nil, logs, func(err error) { reported = append(reported, err) })
	t.Cleanup(composed.close)
	if len(reported) != 0 {
		t.Fatalf("composing reported %v", reported)
	}
	if composed.book == nil {
		t.Fatal("no lease book")
	}
	out := composed.book.Acquire(context.Background(), resourceservice.Subject{Program: `C:\x.exe`}, nil,
		instrument.Card0, 1<<30, 0)
	if out.Outcome.String() != "unavailable" {
		t.Fatalf("a runtime with no rights policy granted %s", out.Outcome)
	}
	logs.mu.Lock()
	records := append([]logstore.Record(nil), logs.records...)
	logs.mu.Unlock()
	if len(records) != 1 || records[0].Level != logstore.LevelInfo || records[0].Attrs["oa_event"] != "resource.refused" ||
		records[0].Attrs["asker.private"] != `C:\x.exe` || records[0].Attrs["answer.private"] != "unavailable" {
		t.Fatalf("the refusal's record: %+v", records)
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "audit.jsonl") {
			t.Fatalf("a lease audit file is left: %s", entry.Name())
		}
	}
}

// leaseRecords is the runtime's log as the lease book writes it.
type leaseRecords struct {
	mu      sync.Mutex
	records []logstore.Record
}

func (l *leaseRecords) Write(r logstore.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r)
	return nil
}
