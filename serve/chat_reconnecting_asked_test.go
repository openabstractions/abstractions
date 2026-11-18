package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// askedHoldRun is an enrolled agent app whose running helper holds a chat
// while the changed-program question about the app's new file is asked
// through the runtime's own asks.
type askedHoldRun struct {
	a       *runtimeAsks
	d       *applicationDirectory
	book    *asks.Book
	subject rwire.Subject
	clock   time.Time
}

func newAskedHoldRun(t *testing.T) *askedHoldRun {
	t.Helper()
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rwire.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	r.applications = d
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	u := &askedHoldRun{d: d, book: book, clock: time.Now(),
		subject: rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "example.exe")}}
	u.a = &runtimeAsks{book: book, rights: r, report: func(err error) { t.Error(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	d.mu.Lock()
	d.now = func() time.Time { return u.clock }
	if d.unconfirmed == nil {
		d.unconfirmed = map[string]selfMark{}
	}
	d.unconfirmed["example"] = selfMark{Kind: "agent", Program: u.subject.Program, Agent: &applicationAgentMark{State: "enrolled"}}
	if d.reconnect.scanned == nil {
		d.reconnect.scanned = map[string]bool{}
	}
	d.reconnect.scanned["example"] = true
	d.addReconnectCandidateLocked("example", self, u.clock, "", "running")
	d.mu.Unlock()
	return u
}

// ask raises the changed-program question about the app's file at image.
func (u *askedHoldRun) ask(t *testing.T, image string) {
	t.Helper()
	if !u.a.askChangedProgram(t.Context(), u.subject, strings.Repeat("a", 64), rights.AppImage{Digest: image}) {
		t.Fatalf("the question about %s was not asked", image)
	}
}

// held reports the image the app's hold names and whether its helper waits
// for the person.
func (u *askedHoldRun) held() (string, bool) {
	u.d.mu.Lock()
	defer u.d.unlock()
	asked := false
	for _, c := range u.d.reconnect.candidates["example"] {
		asked = asked || c.asked
	}
	image, ok := u.d.followAsked["example"]
	return image, ok && asked
}

// later moves the directory's clock by d.
func (u *askedHoldRun) later(d time.Duration) {
	u.d.mu.Lock()
	u.clock = u.clock.Add(d)
	u.d.mu.Unlock()
}

// A changed-program question that expires without an answer ends the hold:
// the running helper keeps its chat for one re-admission bound from then and
// counts as gone past it.
func TestAskedHoldEndsWhenTheQuestionExpires(t *testing.T) {
	u := newAskedHoldRun(t)
	if err := u.book.SetKeyLifetime(asks.ProgramReviewKey, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.book.SetKeyLifetime(asks.ProgramReviewKey, asks.DefaultPendingLifetime) })
	u.ask(t, strings.Repeat("b", 64))
	deadline := testWaitDeadline(t)
	for {
		if _, held := u.held(); !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the hold outlived the expired question")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !chatReconnects(t, u.d, "example", "chat-a") {
		t.Fatal("the expired question ended the chat at once instead of after one bound")
	}
	u.later(reconnectBound)
	if chatReconnects(t, u.d, "example", "chat-a") {
		t.Fatal("after the expired question the helper still holds the chat past its bound")
	}
}

// A question withdrawn for a newer image of the same file keeps the hold:
// the newer question waits for the person, and the helper keeps its chat
// however long that takes.
func TestAskedHoldStaysForANewerImage(t *testing.T) {
	u := newAskedHoldRun(t)
	first, second := strings.Repeat("b", 64), strings.Repeat("c", 64)
	u.ask(t, first)
	if image, held := u.held(); !held || image != first {
		t.Fatalf("the question about the new file left the helper unheld: %q %v", image, held)
	}
	withdrawn := u.book.List(true)
	u.ask(t, second)
	// The first question's wait ends with its withdrawal.
	deadline := testWaitDeadline(t)
	for {
		u.a.changedMu.Lock()
		_, waiting := u.a.changedReviews[withdrawn[0].ID]
		u.a.changedMu.Unlock()
		if !waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the withdrawn question's wait did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if image, held := u.held(); !held || image != second {
		t.Fatalf("the withdrawal for a newer image ended the hold: %q %v", image, held)
	}
	u.later(10 * reconnectBound)
	if !chatReconnects(t, u.d, "example", "chat-a") {
		t.Fatal("the chat stopped waiting while the newer question waits for the person")
	}
}
