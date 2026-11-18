//go:build oa_identitytest && windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestNewImageInUserFolderQuestionWordsAllowAndDenyThroughRuntime(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Log(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	r.firstUse, r.awaitQuestions, r.pendingQuestions = a.admitFirstUse, a.awaitQuestions, a.pendingQuestions
	r.policy.AskChangedProgram = a.askChangedProgram

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	app := filepath.Join(t.TempDir(), "Apps", "Chat", "Chat.exe")
	first := publisherAppBuild(t, self, "changed-1")
	second := publisherAppBuild(t, self, "changed-2")
	third := publisherAppBuild(t, self, "changed-3")
	installPublisherApp(t, app, first)
	const action, resource = "abstraction.router/route", "changed-program-test"
	subject := rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(filepath.Clean(app))}
	if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	peer, stop := connectPublisherApp(t, app)
	if err := r.Require(context.Background(), peer, action, resource); err != nil {
		t.Fatalf("first image: %v", err)
	}
	stop()

	installPublisherApp(t, app, second)
	peer, stop = connectPublisherApp(t, app)
	if err := r.Require(context.Background(), peer, action, resource); err == nil {
		t.Fatal("changed image was permitted without an answer")
	}
	pending := book.List(true)
	if len(pending) != 1 || pending[0].Key != asks.ProgramReviewKey {
		t.Fatalf("changed program question = %+v", pending)
	}
	question := pending[0]
	facts, err := asks.ProgramReviewFactsFromSlots(question.Content.Slots)
	if err != nil || len(facts.Targets) != 1 {
		t.Fatal(facts, err)
	}
	target := facts.Targets[0]
	if target.Program != app || target.Cause != asks.ProgramReviewUnsignedChanged || target.Image != buildSHA(second) || target.Revision != buildSHA(first) {
		t.Fatalf("question facts = %+v", target)
	}
	title, instruction, details, err := asks.ProgramReviewPresentation(question.Content.Slots)
	if err != nil || title != "Chat was changed. Let it keep its permissions?" || instruction != "" ||
		details != `Folder: `+filepath.Dir(app)+"\nOpenAbstractions cannot check who made the new version" ||
		strings.Join(question.Options, ",") != "keep,not_now" {
		t.Fatalf("question words = %q %q %q %v %v", title, instruction, details, question.Options, err)
	}
	if err := r.Require(context.Background(), peer, action, resource); err == nil {
		t.Fatal("changed image was permitted on a second need")
	}
	if again := book.List(true); len(again) != 1 || again[0].ID != question.ID {
		t.Fatalf("a second need asked another question: %+v", again)
	}
	if pin := r.policy.PinOf(context.Background(), subject); pin.Digest != buildSHA(first) {
		t.Fatalf("Ask moved the pin: %+v", pin)
	}
	if _, outcome, err := book.AnswerApplication(question.ID, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	waitPinDigest(t, r, subject, buildSHA(second))
	if err := r.Require(context.Background(), peer, action, resource); err != nil {
		t.Fatalf("after Allow: %v", err)
	}
	stop()

	installPublisherApp(t, app, third)
	peer2, stop2 := connectPublisherApp(t, app)
	defer stop2()
	if err := r.Require(context.Background(), peer2, action, resource); err == nil {
		t.Fatal("third image was permitted without an answer")
	}
	var deny asks.Record
	for _, record := range book.List(true) {
		if record.Key == asks.ProgramReviewKey {
			deny = record
		}
	}
	if deny.ID == "" || deny.ID == question.ID {
		t.Fatalf("third image question = %+v", deny)
	}
	if _, outcome, err := book.AnswerApplication(deny.ID, "not_now"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	waitPinDigest(t, r, subject, buildSHA(third))
	if got := r.policy.Decide(subject, action, resource).Outcome; got == rwire.DecisionOutcomePermitted {
		t.Fatalf("Don't allow left the permit: %v", got)
	}
}

func buildSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func waitPinDigest(t *testing.T, r *runtimeRights, subject rwire.Subject, want string) {
	t.Helper()
	deadline := testWaitDeadline(t)
	for {
		if pin := r.policy.PinOf(context.Background(), subject); pin.Digest == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pin did not reach %s", want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestChangedReviewOnlyActiveOccurrenceCounts(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Error(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	subject := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "Chat.exe")}
	ask := func(digest string) asks.Record {
		if !a.askChangedProgram(context.Background(), subject, strings.Repeat("a", 64), rights.AppImage{Digest: digest}) {
			t.Fatal("ask")
		}
		records := book.List(true)
		if len(records) != 1 {
			t.Fatal(records)
		}
		return records[0]
	}
	first := ask(strings.Repeat("b", 64))
	if ask(strings.Repeat("b", 64)).ID != first.ID {
		t.Fatal("duplicate")
	}
	second := ask(strings.Repeat("c", 64))
	again := ask(strings.Repeat("b", 64))
	if again.ID == first.ID {
		t.Fatal("replayed occurrence")
	}
	for _, rec := range []asks.Record{first, second, again} {
		target, ok := changedProgramTarget(rec)
		if !ok {
			t.Fatal(rec)
		}
		got := a.claimChangedProgram(rec.ID, target)
		if got != (rec.ID == again.ID) {
			t.Fatal(rec.ID, got)
		}

	}
	active := book.List(true)[0]
	target, _ := changedProgramTarget(active)
	if a.claimChangedProgram(active.ID, target) {
		t.Fatal("claimed twice")
	}
	if _, err := book.WithdrawProgramReview(active.ID); err != nil {
		t.Fatal(err)
	}
}
