//go:build windows

package main

import (
	"context"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// rulesOrderFlow is the example integration's wake flow with the start
// permit's resource known, and the person's two rules as switches.
type rulesOrderFlow struct {
	*exampleWakeFlow
	resource string
}

func newRulesOrderFlow(t *testing.T) *rulesOrderFlow {
	t.Helper()
	f := &rulesOrderFlow{exampleWakeFlow: newExampleWakeFlow(t, "")}
	f.h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, _, target string) string {
		f.resource = target
		return "pending"
	}
	// Learn the start permit's resource from one pass with all tools
	// allowed and no start permit, then take the tools rule back.
	f.allTools(t, true)
	key, r, _ := f.send(9)
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, r); err != nil || f.resource == "" {
		t.Fatalf("the start permit's resource %q: %v", f.resource, err)
	}
	f.allTools(t, false)
	return f
}

// allTools sets or takes back the person's rule that lets the sender's
// turns use all of the integration's tools.
func (f *rulesOrderFlow) allTools(t *testing.T, allow bool) {
	t.Helper()
	subject := rights.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}
	var err error
	if allow {
		err = f.policy.policy.Set(subject, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true)
	} else {
		err = f.policy.policy.Revoke(subject, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// allow is the person's Allow of the sender's turns: all tools and the
// start permit.
func (f *rulesOrderFlow) allow(t *testing.T) {
	t.Helper()
	f.allTools(t, true)
	if err := f.policy.policy.Set(rights.Subject{Account: f.actor.Account, Program: f.actor.Program}, grants.ApplicationMessageStartAction, f.resource, true); err != nil {
		t.Fatal(err)
	}
}

func (f *rulesOrderFlow) start(t *testing.T, key string) *messageStartAttempt {
	t.Helper()
	current, err := f.store.readRecord(f.run.ctx, key)
	if err != nil || current == nil {
		t.Fatalf("message %s: %v", key, err)
	}
	return current.Start
}

// restart is the runtime started again over the same message store and
// rules: a new applications host with nothing in memory.
func (f *rulesOrderFlow) restart(t *testing.T) {
	t.Helper()
	store, err := openMessageStore(f.storeRoot, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.run.ctx)
	h := &applicationsHost{directory: f.run.d, messages: store, messageRights: f.policy, ctx: ctx, cancel: cancel, integrations: f.helper, report: func(err error) { t.Log(err) }}
	h.messageStartSettings = f.h.messageStartSettings
	t.Cleanup(func() {
		cancel()
		h.personStops.Wait()
	})
	f.h, f.store = h, store
}

// After the person's Allow the waiting message wakes its chat, whichever
// pass read it first: a pass that read the message before an earlier pass
// recorded work_not_allowed, and decided under the Allow, claims the start
// and wakes the chat once, also across a runtime restart between the two
// passes. In the other order, a pass that decided under the older rules
// never replaces work_not_allowed recorded under newer ones: the person's
// rule taken back keeps the chat closed.
func TestWakeAfterAllowComparesTheRulesEachPassRead(t *testing.T) {
	// The reverse: the refusing pass records under the older rules, the
	// Allow is committed, and a pass that read the message before the
	// record reads from after the Allow and claims.
	t.Run("not allowed, Allow, restart, permitted", func(t *testing.T) {
		f := newRulesOrderFlow(t)
		before := len(f.helper.calls())
		key, read, _ := f.send(0)
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		if start := f.start(t, key); start == nil || start.State != messageStartWorkNotAllowed || start.RulesAt == nil {
			t.Fatalf("the pass before the Allow recorded %+v", start)
		}
		f.allow(t)
		f.restart(t)
		// read is the message as the later pass read it, before the record.
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		if got := len(f.helper.calls()) - before; got != 1 {
			t.Fatalf("the chat was woken %d times after the Allow; want once", got)
		}
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		if got := len(f.helper.calls()) - before; got != 1 {
			t.Fatalf("one Allow woke the chat %d times", got)
		}
	})
	t.Run("two passes that both read the record", func(t *testing.T) {
		f := newRulesOrderFlow(t)
		before := len(f.helper.calls())
		key, read, _ := f.send(0)
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		f.allow(t)
		both, err := f.store.readRecord(f.run.ctx, key)
		if err != nil || both == nil || both.Start == nil || both.Start.State != messageStartWorkNotAllowed {
			t.Fatalf("the record both passes read: %+v %v", both, err)
		}
		for range 2 {
			if err := f.h.progressMessageStartSettled(f.run.ctx, key, both); err != nil {
				t.Fatal(err)
			}
		}
		if got := len(f.helper.calls()) - before; got != 1 {
			t.Fatalf("two passes that read one record woke the chat %d times; want once", got)
		}
	})
	t.Run("a record without a position", func(t *testing.T) {
		f := newRulesOrderFlow(t)
		before := len(f.helper.calls())
		key, read, _ := f.send(0)
		// work_not_allowed as an earlier release, or a pass that could not
		// read the rules' position, recorded it.
		if err := f.store.updateMessageNotice(f.run.ctx, key, read.Token, func(current *messageRecord) {
			current.Start = &messageStartAttempt{Resource: f.resource, Attempt: messageStartAttemptID(key, read.Token), At: f.store.now().UnixMilli(), State: messageStartWorkNotAllowed}
		}); err != nil {
			t.Fatal(err)
		}
		f.allow(t)
		// A pass that never read the record leaves it.
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		if got := len(f.helper.calls()) - before; got != 0 {
			t.Fatalf("a pass that did not read a record without a position woke the chat %d times", got)
		}
		// A pass that read it claims the start.
		fresh, err := f.store.readRecord(f.run.ctx, key)
		if err != nil || fresh == nil {
			t.Fatal(err)
		}
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, fresh); err != nil {
			t.Fatal(err)
		}
		if got := len(f.helper.calls()) - before; got != 1 {
			t.Fatalf("the pass that read the record woke the chat %d times; want once", got)
		}
	})
	// The Allow is committed (P1); the allowed pass reads from P1; the
	// person's No is committed (P2); the refusing pass reads its rules with
	// the No and records work_not_allowed at P2, wherever it started; then
	// the allowed pass claims. Its reads started before P2: the No stands.
	t.Run("Allow, allowed pass reads, No, refusing pass records, allowed pass claims", func(t *testing.T) {
		f := newRulesOrderFlow(t)
		before := len(f.helper.calls())
		f.allow(t)
		key, read, _ := f.send(0)
		ran := false
		messageStartClaiming = func(claimed string) {
			if claimed != key || ran {
				return
			}
			ran = true
			// The person takes all tools back; a pass reading the newer
			// rules records work_not_allowed before the older pass claims.
			f.allTools(t, false)
			fresh, err := f.store.readRecord(f.run.ctx, key)
			if err != nil {
				t.Error(err)
				return
			}
			if err := f.h.progressMessageStart(f.run.ctx, key, fresh); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { messageStartClaiming = nil })
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, read); err != nil {
			t.Fatal(err)
		}
		if !ran {
			t.Fatal("the pass under the older rules did not reach its claim")
		}
		if start := f.start(t, key); start == nil || start.State != messageStartWorkNotAllowed {
			t.Fatalf("the newer rules' record was replaced: %+v", start)
		}
		if got := len(f.helper.calls()) - before; got != 0 {
			t.Fatalf("a pass under the older rules woke the chat %d times", got)
		}
	})
}
