//go:build windows

package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// twoAllowsSender is one direction of the message pair: the sending
// process, its subject and the receiver it names.
type twoAllowsSender struct {
	peer     *identity.Peer
	call     *listen.FramedCall
	subject  rwire.Subject
	receiver string
}

// askAsSender raises sender's message question the way the asks host does
// for a request on sender's own connection: the runtime prepares it from the
// sender's peer, and the Book admits it in the sender's scope with the
// sender's image as the asker.
func askAsSender(t *testing.T, ctx context.Context, a *runtimeAsks, s twoAllowsSender, key string) asks.Record {
	t.Helper()
	intent := messagePermissionIntent(s.receiver, key)
	deadline := testWaitDeadline(t)
	for {
		prepared, err := a.preparePermission(ctx, s.peer, intent)
		if err != nil {
			t.Fatal(err)
		}
		if prepared.Outcome == askswire.PermissionOutcomeUnavailable && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if prepared.Outcome != askswire.PermissionOutcomePending {
			t.Fatal("the message question is not pending", s.receiver, prepared.Outcome)
		}
		publisher := asks.Publisher{}
		if code, proof := s.peer.Code.Get(); proof > identity.ProofNone {
			publisher = asks.CodePublisher(code)
		}
		if image, ok := rights.ObserveAsker(s.peer, time.Now()); ok {
			publisher.Image = image
		}
		pin, err := s.call.RetainProcess()
		seen := listen.SeenBy(pin, err)
		if pin != nil {
			pin.Close()
		}
		scope := asksservice.PermissionScope(s.subject.Account, s.subject.Program)
		record, outcome, err := a.book.AskTypedPermissionAuthorizedFrom(scope, s.subject.Program, key, prepared.Permission, seen, publisher, func() error {
			if prepared.Recheck != nil {
				return prepared.Recheck()
			}
			return nil
		})
		if err != nil || outcome != "pending" {
			t.Fatal("the message question was not admitted", outcome, err)
		}
		return record
	}
}

// Two message permissions, one each way between two unsigned agents, are
// answered Allow by the person at the same moment, while both programs'
// image pins are saved and an unrelated rule is edited. Every question that
// settled as allowed has its rule on disk, the rule holds after a new start
// of the rights store, and the next request is admitted. An Allow that was
// not saved says so and its question is asked again.
func TestTwoMessageAllowsAtOnceAreBothKept(t *testing.T) {
	f, _, _ := messagePermissionFixture(t)
	ctx, cancel := context.WithDeadline(f.run.ctx, testWaitDeadline(t))
	defer cancel()
	a := f.run.f.a
	// The runtime start marks each answer with the rights audit position.
	a.book.SetAuditSeq(func() (uint64, string, error) { return a.rights.policy.AuditMark(context.Background()) })
	questions, policy := graphEditTestOperators(t, a)
	senders := make([]twoAllowsSender, 0, 2)
	for _, row := range []struct {
		call     *listen.FramedCall
		receiver string
	}{{f.reader.call, "other-agent"}, {f.other.call, "native-agent"}} {
		peer, err := row.call.Peer()
		if err != nil {
			t.Fatal(err)
		}
		subject, err := enforce.SubjectFromPeer(peer)
		if err != nil {
			t.Fatal(err)
		}
		senders = append(senders, twoAllowsSender{peer: peer, call: row.call, subject: subject, receiver: row.receiver})
	}
	unrelated := f.run.f.cli
	const rounds = 8
	saved, released := 0, 0
	for round := range rounds {
		ids := make([]string, len(senders))
		for i, s := range senders {
			ids[i] = askAsSender(t, ctx, a, s, "two-allows-"+string(rune('a'+round))+"-"+string(rune('0'+i))).ID
		}
		start := make(chan struct{})
		answered := make([]grants.PermissionAnswered, len(senders))
		errs := make([]error, len(senders))
		var answers, others sync.WaitGroup
		for i := range senders {
			answers.Go(func() {
				<-start
				answered[i], errs[i] = grants.AnswerPermissionQuestion(ctx, questions, policy, a.rights.owner, ids[i], "allow")
			})
		}
		stop := make(chan struct{})
		for _, s := range senders {
			others.Go(func() {
				<-start
				bound := rights.WithBoundPeer(ctx, s.peer)
				for {
					a.rights.policy.DecideContext(bound, s.subject, ActionApplicationMessage, "app:"+s.receiver)
					select {
					case <-stop:
						return
					default:
					}
				}
			})
		}
		others.Go(func() {
			<-start
			permit := round%2 == 0
			for ctx.Err() == nil {
				revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				edit := rights.RuleEdit{By: f.run.f.panel}
				if permit {
					edit.Permit = &permit
				}
				out, err := a.rights.policy.ChangeRule(revision, unrelated, inference.ActionComplete, "two-allows-unrelated", edit, func() error { return nil })
				if err != nil {
					t.Error(err)
					return
				}
				if out.Outcome != rwire.PolicyEditOutcomeConflict {
					return
				}
			}
		})
		close(start)
		answers.Wait()
		close(stop)
		others.Wait()
		for i, s := range senders {
			record, found, err := a.book.ApplicationRecord(ids[i])
			if err != nil {
				t.Fatal("round", round, "question", ids[i], err)
			}
			settled := found && !record.Pending() && record.Option == "allow"
			decision := a.rights.decide(rights.WithBoundPeer(ctx, s.peer), s.subject, ActionApplicationMessage, "app:"+s.receiver)
			if settled {
				if decision.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("round %d: the Allow of %s to %s settled but its rule is missing: %v; answer %+v %v", round, s.subject.Program, s.receiver, decision.Outcome, answered[i], errs[i])
				}
				saved++
				continue
			}
			if !answered[i].NotSaved {
				t.Fatalf("round %d: the Allow of %s to %s was lost without saying so: %+v %v; record %+v", round, s.subject.Program, s.receiver, answered[i], errs[i], record)
			}
			released++
		}
		// The rules are on disk: a new start of the rights store reads them.
		reopened, err := rights.LoadDecisionPolicy(a.rights.path, slices.Concat(rwire.ResourceActions, askswire.ResourceActions, []string{inference.ActionComplete, ActionLend}))
		closePolicyAtCleanup(t, reopened)
		if err != nil {
			t.Fatal(err)
		}
		if err := reopened.RegisterAction(ActionApplicationMessage); err != nil {
			t.Fatal(err)
		}
		for i, s := range senders {
			record, _, _ := a.book.ApplicationRecord(ids[i])
			if record.Option != "allow" || record.Pending() {
				continue
			}
			if got := reopened.DecideContext(rights.WithBoundPeer(ctx, s.peer), s.subject, ActionApplicationMessage, "app:"+s.receiver); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("round %d: the Allow of %s to %s is gone after a new start: %v", round, s.subject.Program, s.receiver, got.Outcome)
			}
		}
		reopened.Close()
		// The next request is admitted without a question.
		for i, s := range senders {
			prepared, err := a.preparePermission(ctx, s.peer, messagePermissionIntent(s.receiver, "two-allows-next"))
			want := askswire.PermissionOutcomePermitted
			if answered[i].NotSaved {
				want = askswire.PermissionOutcomePending
			}
			if err != nil || prepared.Outcome != want {
				t.Fatalf("round %d: the next request of %s to %s reads %v, want %v (%v)", round, s.subject.Program, s.receiver, prepared.Outcome, want, err)
			}
		}
		// The person removes both rules; the next round asks afresh.
		for _, s := range senders {
			revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := a.rights.policy.ChangeRule(revision, s.subject, ActionApplicationMessage, "app:"+s.receiver, rights.RuleEdit{By: f.run.f.panel}, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatal("round", round, out, err)
			}
		}
	}
	t.Logf("%d Allows saved, %d released and reported, over %d rounds", saved, released, rounds)
}
