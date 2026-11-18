package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	downloadoperators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Delete partial file goes through the one gate: the Panel window and an
// app are held for one question naming the size and the model, Allow
// deletes once, and with no presenter nothing is deleted.
// The gate writes the Activity line.
func TestDeletePartialIsHeldForThePersonsAnswer(t *testing.T) {
	c, r := changeGateUnit(t, true)
	r.operatorDirect = func(*identity.Peer) bool { return true }
	lines := &recordSink{}
	r.elevated.logs = lines
	var watching atomic.Bool
	c.presenter = watching.Load
	caller := &acceptanceprovider.AuthenticatedSubject{Account: r.owner, Program: r.operators[1]}
	act := downloadserve.HeldAct{Key: "download.partial_delete\x00op-1", Words: "delete the 6.1 GB kept from qwen's download",
		Detail: "Deletes: 6.1 GB kept from qwen's download", Action: "abstraction.download/partial.delete", Resource: "abstraction.download/operator@1"}
	deleted := 0
	perform := func(context.Context) any { deleted++; return "deleted" }
	if _, err := c.confirmDownload(context.Background(), &identity.Peer{}, caller, act, perform); err == nil || err.Error() != errHeldNoPresenter.Error() || deleted != 0 {
		t.Fatalf("with no presenter: %v, %d deleted", err, deleted)
	}
	watching.Store(true)
	type answer struct {
		v   any
		err error
	}
	out := make(chan answer, 2)
	for range 2 {
		go func() {
			v, err := c.confirmDownload(context.Background(), &identity.Peer{}, caller, act, perform)
			out <- answer{v, err}
		}()
	}
	question := pendingAsks(t, c.asks.book, 1)[0]
	heldCalls(t, c, 2)
	if want := "Let the OpenAbstractions Panel delete the 6.1 GB kept from qwen's download? Program "; !strings.Contains(question.Text, want) {
		t.Fatalf("the question read %q, want %q", question.Text, want)
	}
	if _, _, err := c.asks.book.AnswerApplication(question.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := <-out; got.err != nil || got.v != "deleted" {
			t.Fatalf("an allowed call read %+v", got)
		}
	}
	if deleted != 1 {
		t.Fatalf("Allow deleted %d times", deleted)
	}
	// The gate writes the one Activity line for the act it performed.
	var acts []map[string]string
	for _, line := range lines.records {
		if line.Attrs["oa_event"] == operatorActEvent {
			acts = append(acts, line.Attrs)
		}
	}
	if len(acts) != 1 || acts[0]["route"] != "allowed" || acts[0]["outcome"] != "done" || acts[0]["act"] != act.Detail || acts[0]["action"] != act.Action || acts[0]["program"] != caller.Program {
		t.Fatalf("the gate's Activity lines: %v", acts)
	}
	// An allowed act that deleted nothing reads its outcome, never Done.
	act.Key += "\x00again"
	refused := make(chan error, 1)
	go func() {
		_, err := c.confirmDownload(context.Background(), &identity.Peer{}, caller, act, func(context.Context) any {
			return downloadoperators.DeletePartialResult{Outcome: downloadoperators.DeletePartialOutcomeInUse}
		})
		refused <- err
	}()
	if _, _, err := c.asks.book.AnswerApplication(pendingAsks(t, c.asks.book, 1)[0].ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if err := <-refused; err != nil {
		t.Fatal(err)
	}
	last := lines.records[len(lines.records)-1]
	if last.Attrs["oa_event"] != operatorActEvent || last.Attrs["outcome"] != "in_use" || !strings.HasPrefix(last.Msg, "Not done for ") {
		t.Fatalf("the line of an act that did nothing: %q %v", last.Msg, last.Attrs)
	}
}

// A held act refused by a limit on open questions says which limit: the
// command reads the requester's own sentence, never a bare failure.
func TestAHeldActNamesTheFullQuestionLimit(t *testing.T) {
	c, r := changeGateUnit(t, true)
	r.operatorDirect = func(*identity.Peer) bool { return true }
	c.presenter = func() bool { return true }
	if err := r.policy.RegisterAction("example.app/use"); err != nil {
		t.Fatal(err)
	}
	caller := &acceptanceprovider.AuthenticatedSubject{Account: r.owner, Program: r.operators[1]}
	by := rwire.Subject{Account: caller.Account, Program: caller.Program}
	for i := range maxPendingPerRequester {
		rule := rwire.PolicyRule{Subject: rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "app.exe")}, Action: "example.app/use", Resource: fmt.Sprint(i), Permit: true}
		if req, outcome := c.admitWith(by, requester{words: panelRequester}, rwire.PolicyChange{Kind: rwire.ChangeKindSetRule, Rule: &rule}, nil); req == nil {
			t.Fatalf("request %d: %v", i, outcome)
		}
	}
	act := downloadserve.HeldAct{Key: "download.partial_delete\x00op-full", Words: "delete the 6.1 GB kept from qwen's download",
		Detail: "Deletes: 6.1 GB kept from qwen's download", Action: "abstraction.download/partial.delete", Resource: "abstraction.download/operator@1"}
	_, err := c.confirmDownload(context.Background(), &identity.Peer{}, caller, act, func(context.Context) any { return "deleted" })
	if want := "Not deleted: The OpenAbstractions Panel has too many questions open. Answer them, then try again."; err == nil || err.Error() != want {
		t.Fatalf("the full limit read %v, want %q", err, want)
	}
}

// heldCalls waits until the one pending held request counts calls waiting
// on it, so an answer reaches every call that joined.
func heldCalls(t *testing.T, c *rightsChanges, calls int) {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for {
		c.mu.Lock()
		waiting := 0
		for _, req := range c.requests {
			if req.held && req.outcome == rwire.ChangeRequestOutcomePending {
				waiting = req.waiting
			}
		}
		c.mu.Unlock()
		if waiting == calls {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%d calls wait on the held request, want %d", waiting, calls)
		case <-time.After(questionPoll):
		}
	}
}

// questionPoll is how often a test reads held questions again; each wait
// itself ends with the test's context.
const questionPoll = time.Millisecond

// pendingAsks waits until count questions are pending in book and
// returns them.
func pendingAsks(t *testing.T, book *asks.Book, count int) []asks.Record {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for {
		records, _, err := book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		var open []asks.Record
		for _, q := range records {
			if q.Pending() {
				open = append(open, q)
			}
		}
		if len(open) == count {
			return open
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%d questions pending, want %d", len(open), count)
		case <-time.After(questionPoll):
		}
	}
}
