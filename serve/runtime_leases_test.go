package main

import (
	"context"
	"os"
	"path/filepath"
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
// Asking a lease back needs no installed rule: the yield switch is on by
// default and the person's deny on one app's program is the off switch
// (RES-L3). No stock engine and no host: name gets a yield rule.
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

// The person's off switch for one app's memory is enforced by the runtime's
// own lease book: the book the runtime composes (leaseBookOptions) decides
// abstraction.resource/yield through the runtime's rights for its own program
// on the holder's program. A deny on X keeps X's lease and the book asks Y
// instead; with no rule the book asks X, the first planned lease, as before.
func TestTheYieldSwitchKeepsADeniedAppsMemory(t *testing.T) {
	const gib = int64(1) << 30
	x := resourceservice.Subject{Program: filepath.Join(t.TempDir(), "comfyui.exe"), Account: "S-1-5-21-7-1001"}
	y := resourceservice.Subject{Program: filepath.Join(t.TempDir(), "modelhostd.exe"), Account: "S-1-5-21-7-1001"}
	asker := resourceservice.Subject{Program: filepath.Join(t.TempDir(), "krita.exe"), Account: "S-1-5-21-7-1001"}
	for _, deny := range []bool{true, false} {
		state := t.TempDir()
		rights := testRights(t, state)
		if err := rights.policy.RegisterAction(resourceservice.ActionYield); err != nil {
			t.Fatal(err)
		}
		if deny {
			if err := rights.policy.Set(rights.self(), resourceservice.ActionYield, x.Program, false); err != nil {
				t.Fatal(err)
			}
		}
		in := instrument.NewFixed()
		samples := map[string]instrument.Sample{
			x.Program: {PID: 11, Program: x.Program, Account: x.Account, Amount: 20 * gib},
			y.Program: {PID: 12, Program: y.Program, Account: y.Account, Amount: 20 * gib},
		}
		var mu sync.Mutex
		measure := func() {
			mu.Lock()
			defer mu.Unlock()
			var rows []instrument.Sample
			for _, sample := range samples {
				rows = append(rows, sample)
			}
			in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib, Samples: rows})
		}
		in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib})
		composed := &runtimeResources{table: resourceservice.NewTable(in, nil, time.Nanosecond), path: filepath.Join(state, "resources")}
		options := leaseBookOptions(composed, nil, rights, job.PlatformGPU)
		// Holding is not under test; the yield switch is the production one.
		options.Hold = func(context.Context, *identity.Peer, string, string) error { return nil }
		options.KeepAwake, options.KeepSystemAwake = nil, nil
		book, err := resourceservice.OpenBook(options)
		if err != nil {
			t.Fatal(err)
		}
		for _, holder := range []resourceservice.Subject{x, y} {
			if out := book.Acquire(context.Background(), holder, &identity.Peer{}, instrument.Card0, 20*gib, 0); out.Lease == nil {
				t.Fatalf("%s: lease read %s", holder.Program, out.Outcome)
			}
			time.Sleep(time.Millisecond) // x's lease is the older one
		}
		measure()
		ctx, cancel := context.WithCancel(context.Background())
		var asked sync.Map
		for _, holder := range []resourceservice.Subject{x, y} {
			go func(holder resourceservice.Subject) {
				page, err := book.Observe(ctx, holder, "", 30000)
				if err != nil || len(page.Requests) == 0 {
					return
				}
				asked.Store(holder.Program, true)
				mu.Lock()
				delete(samples, holder.Program)
				mu.Unlock()
				measure()
				book.Answer(holder, page.Requests[0].ID, rwire.YieldAnswerYielded, "")
			}(holder)
		}
		out := book.Acquire(context.Background(), asker, &identity.Peer{}, instrument.Card0, 20*gib, 20000)
		cancel()
		_, askedX := asked.Load(x.Program)
		_, askedY := asked.Load(y.Program)
		if out.Lease == nil || askedX == deny || askedY != deny {
			t.Fatalf("deny=%v: %s, asked x=%v y=%v, records %+v", deny, out.Outcome, askedX, askedY, out.Asked)
		}
		if deny && (len(out.Asked) != 2 || out.Asked[0].Holder != x.Program ||
			out.Asked[0].Answer != "refused: the person keeps Comfyui's memory" || out.Asked[1].Answer != resourceservice.AnswerYielded) {
			t.Fatalf("a kept holder reads %+v", out.Asked)
		}
	}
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
