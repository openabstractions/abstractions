//go:build windows

package main

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

func retireAnnounce(t *testing.T, f *messagesObserveRun, proc identity.Process, session, instance string, contexts ...string) wire.ApplicationChange {
	t.Helper()
	presence := wire.ApplicationPresence{Application: "native-agent", Instance: instance, LeaseMs: 30000, Interfaces: []wire.ApplicationInterface{}}
	for _, name := range contexts {
		presence.Contexts = append(presence.Contexts, wire.ApplicationContext{Name: name})
	}
	return f.run.d.announceFromProcess(f.run.ctx, f.self, session, &proc, presence)
}

// Forty helpers, each its own process with a source and a chat instance,
// lose their admission at once and announce again: the same process's older
// instance of the same key is retired or not counted, so the burst needs 80
// of the 128 slots. Another process's same-named instance stays (ruling
// 2026-11-26, 6).
func TestPresenceBurstOfFortyHelpersStaysUnderTheCap(t *testing.T) {
	f := messagesObserveFixture(t)
	start := time.Now()
	process := func(i int) identity.Process {
		return identity.Process{PID: 40000 + i, Generation: 1, StartTime: start}
	}
	for round := 0; round < 3; round++ {
		for i := range 40 {
			for _, name := range []string{fmt.Sprintf("native-%02d", i), fmt.Sprintf("chat-%02d", i)} {
				if out := retireAnnounce(t, f, process(i), "windows:1", "", name); out.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal("burst announce refused", round, i, out)
				}
			}
		}
		f.run.d.mu.Lock()
		count := len(f.run.d.instances)
		f.run.d.mu.Unlock()
		if count != 80 {
			t.Fatal("instances after a burst", round, count)
		}
	}
	other := retireAnnounce(t, f, identity.Process{PID: 49999, Generation: 1, StartTime: start}, "windows:1", "", "native-00")
	if other.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(other)
	}
	retireAnnounce(t, f, process(0), "windows:1", "", "native-00")
	f.run.d.mu.Lock()
	_, kept := f.run.d.instances[other.Instance]
	f.run.d.mu.Unlock()
	if !kept {
		t.Fatal("another process's same-named instance was retired")
	}
}

// A process's older instance that opened its inbox does not count against
// capacity while its re-admission announces, and the inbox takeover retires
// it with no presence end and no lapse line.
func TestPresenceTakeoverRetiresOwnOpenedInstance(t *testing.T) {
	f := messagesObserveFixture(t)
	var lapses atomic.Int64
	f.run.d.mu.Lock()
	f.run.d.presenceLapsed = func(string, string, string, time.Time) { lapses.Add(1) }
	f.run.d.mu.Unlock()
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, _, session, proc, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	client := messagesStateClient(f.reader)
	first := retireAnnounce(t, f, proc, session, "", "kept-context")
	if opened, err := client.InboxOpen(first.Instance, "kept-context", ""); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatal(opened, err)
	}
	// Fill every other slot with other processes' instances.
	f.run.d.mu.Lock()
	filler := 128 - len(f.run.d.instances)
	f.run.d.mu.Unlock()
	for i := range filler {
		if out := retireAnnounce(t, f, identity.Process{PID: 50000 + i, Generation: 1, StartTime: time.Now()}, session, "", fmt.Sprintf("filler-%03d", i)); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal("filler", i, out)
		}
	}
	second := retireAnnounce(t, f, proc, session, "", "kept-context")
	if second.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the process's own opened instance counted against capacity", second)
	}
	if opened, err := client.InboxOpen(second.Instance, "kept-context", ""); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatal(opened, err)
	}
	f.run.d.mu.Lock()
	_, older := f.run.d.instances[first.Instance]
	f.run.d.expireLocked()
	f.run.d.mu.Unlock()
	if older || lapses.Load() != 0 {
		t.Fatal("takeover kept the older instance or recorded a lapse", older, lapses.Load())
	}
}

// Every enrollment decision answers forbidden or ended; invalid is only for
// malformed input (ruling 2026-11-26, 2).
func TestEnrollmentDecisionsNeverAnswerInvalid(t *testing.T) {
	f := messagesObserveFixture(t)
	if out := f.run.d.announceInSession(f.run.ctx, f.self, "windows:1", wire.ApplicationPresence{Application: "unregistered-agent", LeaseMs: 30000, Contexts: []wire.ApplicationContext{{Name: "c"}}}); out.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal("unregistered name", out)
	}
	if out := f.run.d.announceInSession(f.run.ctx, f.otherSubject, "windows:1", wire.ApplicationPresence{Application: "native-agent", LeaseMs: 30000, Contexts: []wire.ApplicationContext{{Name: "c"}}}); out.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal("another program's name", out)
	}
	if out := f.run.d.announceInSession(f.run.ctx, f.self, "", wire.ApplicationPresence{Application: "native-agent", LeaseMs: 30000, Contexts: []wire.ApplicationContext{{Name: "c"}}}); out.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal("no session", out)
	}
	client := messagesStateClient(f.reader)
	if out, err := client.InboxOpen("unknown-instance", "c", ""); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("unknown instance", out, err)
	}
	if out, err := f.reader.InboxOpenChat("unknown-instance", "c", "", msg.ChatBinding{ChatID: "chat", SourceInstance: "unknown-instance"}); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("unknown chat instance", out, err)
	}
	// Malformed input alone answers invalid.
	if out := f.run.d.announceInSession(f.run.ctx, f.self, "windows:1", wire.ApplicationPresence{Application: "native-agent", LeaseMs: 1, Contexts: []wire.ApplicationContext{{Name: "c"}}}); out.Outcome != wire.ApplicationOutcomeInvalid {
		t.Fatal("malformed lease", out)
	}
}
