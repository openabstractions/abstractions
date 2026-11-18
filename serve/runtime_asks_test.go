package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// Inputs retain their authored spelling; expected records use identity's
// subject-program owner, including an 8.3 TEMP parent.
func expectedSubjectProgram(program string) string {
	return identity.NormalizeSubjectProgram(program)
}

func firstUseBook(t *testing.T) (*runtimeAsks, *asks.Book) {
	t.Helper()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return &runtimeAsks{book: book, rights: &runtimeRights{owner: owner.Uid}, scope: "asks-owner-program@1:runtime", display: "runtime.exe",
		report: func(err error) { t.Error(err) }}, book
}

type firstUseChatCallerContext struct {
	context.Context
	current bool
}

func (c firstUseChatCallerContext) ChatDecisionCallerCurrent() bool { return c.current }

type pairedChatCaptureFixture struct {
	context.Context
	current func() bool
	stale   bool
}

func (c *pairedChatCaptureFixture) ChatPermissionProofGuard() func() bool { return c.current }
func (c *pairedChatCaptureFixture) NoteStaleChatPermissionProof()         { c.stale = true }

func TestPairedChatInputKeepsItsPermissionCapture(t *testing.T) {
	r, a, book := inputAsks(t)
	subject := inference.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "fixture.exe")}
	var newest atomic.Uint64
	newest.Store(1)
	var retire bool
	r.pairedInputWithContext = func(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string) string {
		if retire {
			// Both paired Rights reads have returned. Replace the caller
			// capture before entering the real Book edit.
			newest.Add(1)
		}
		return a.admitPairedInputWithContext(ctx, subject, publisher, resource)
	}
	resource := inference.InputResource(inference.InputImage)
	retire = true
	stale := &pairedChatCaptureFixture{Context: t.Context(), current: func() bool { return newest.Load() == 1 }}
	if id := r.askPairedQuestion(stale, subject, resource); id != "" || !stale.stale {
		t.Fatalf("superseded paired input returned %q, stale=%t", id, stale.stale)
	}
	if records, _, err := book.ApplicationHistory(); err != nil || len(records) != 0 {
		t.Fatalf("superseded paired input wrote records: %+v %v", records, err)
	}
	retire = false
	fresh := &pairedChatCaptureFixture{Context: t.Context(), current: func() bool { return newest.Load() == 2 }}
	id := r.askPairedQuestion(fresh, subject, resource)
	records, _, err := book.ApplicationHistory()
	if err != nil || id == "" || fresh.stale || len(records) != 1 || records[0].ID != id || records[0].Permission == nil ||
		len(records[0].Permission.Targets) != 2 || !records[0].Pending() {
		t.Fatalf("current paired input lost its question: %q %+v %v", id, records, err)
	}
}

func TestFirstUseRequiresCurrentMarkedChatCaller(t *testing.T) {
	for _, name := range []string{"superseded", "current", "unmarked"} {
		t.Run(name, func(t *testing.T) {
			policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), firstUseActions)
			closePolicyAtCleanup(t, policy)
			if err != nil {
				t.Fatal(err)
			}
			a, book := firstUseBook(t)
			r := &runtimeRights{policy: policy, owner: a.rights.owner, firstUse: a.admitFirstUse}
			a.rights = r
			subject := inference.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "fixture.exe")}
			asked := &inference.Asked{}
			ctx := enforce.WithExpectedHostBinding(inference.WithAsked(t.Context(), asked), "fixture", "committed-binding")
			if name != "unmarked" {
				ctx = firstUseChatCallerContext{Context: ctx, current: name == "current"}
			}
			decision, err := r.decideInference(ctx, subject, inference.ActionComplete, inference.ResourceHost("fixture"))
			if err != nil || decision != rwire.DecisionOutcomeNotGranted.String() {
				t.Fatalf("decision = %q, %v", decision, err)
			}
			records, _, err := book.ApplicationHistory()
			if err != nil {
				t.Fatal(err)
			}
			if name == "superseded" {
				if len(asked.IDs()) != 0 || len(records) != 0 {
					t.Fatalf("superseded caller created a question: %v, %d records", asked.IDs(), len(records))
				}
				return
			}
			if ids := asked.IDs(); len(ids) != 1 || len(records) != 1 || records[0].ID != ids[0] {
				t.Fatalf("question %v must match the one Book record: %+v", ids, records)
			}
		})
	}
}

// TestFirstUseAdmissionRecordsRequesterPublisher: the runtime records the
// requester's publisher with the first-use question it admits (ASK-A6). The
// evidence is taken once, when a new question is admitted; a replay of the
// pending question takes none.
func TestFirstUseAdmissionRecordsRequesterPublisher(t *testing.T) {
	a, book := firstUseBook(t)
	calls := 0
	evidence := func() asks.Publisher {
		calls++
		return asks.Publisher{Subject: "Test Signer", Trusted: true}
	}
	subject := rwire.Subject{Account: a.rights.owner, Program: filepath.Join(t.TempDir(), "opencode.exe")}
	a.admitFirstUse(context.Background(), subject, evidence, host.ModelLookupAction, "hf")
	a.admitFirstUse(context.Background(), subject, evidence, host.ModelLookupAction, "hf")
	records, _, err := book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatalf("one first-use question expected: %+v %v", records, err)
	}
	if r := records[0]; r.About != expectedSubjectProgram(subject.Program) || r.Publisher != "Test Signer" || !r.PublisherTrusted {
		t.Fatalf("the question must carry the requester's publisher: %+v", r)
	}
	if calls != 1 {
		t.Fatalf("publisher evidence taken %d times, want once", calls)
	}
}

// TestExpiredFirstUseQuestionIsAskedAgain: a first-use question nobody
// answered within its lifetime (ASK-A7) is replaced on the next refusal by a
// new question under the same key; expiry consumes no generation.
func TestExpiredFirstUseQuestionIsAskedAgain(t *testing.T) {
	// The question's lifetime runs on the bubble's clock: the reads before
	// it ends take no time there, however loaded the machine is.
	synctest.Test(t, func(t *testing.T) {
		a, book := firstUseBook(t)
		if err := book.SetPendingLifetime(200 * time.Millisecond); err != nil {
			t.Fatal(err)
		}
		subject := rwire.Subject{Account: a.rights.owner, Program: filepath.Join(t.TempDir(), "opencode.exe")}
		a.admitFirstUse(context.Background(), subject, nil, host.ModelLookupAction, "hf")
		first, _, err := book.ApplicationHistory()
		if err != nil || len(first) != 1 {
			t.Fatalf("first question %+v %v", first, err)
		}
		time.Sleep(300 * time.Millisecond)
		if expired, _, err := book.ApplicationHistory(); err != nil || len(expired) != 0 {
			t.Fatalf("the expired question must no longer be listed: %+v %v", expired, err)
		}
		a.admitFirstUse(context.Background(), subject, nil, host.ModelLookupAction, "hf")
		second, _, err := book.ApplicationHistory()
		if err != nil || len(second) != 1 || second[0].ID == first[0].ID || !second[0].Pending() {
			t.Fatalf("a refusal after expiry must ask again: %+v %v", second, err)
		}
		sum := sha256.Sum256([]byte(expectedSubjectProgram(subject.Program) + "\x00" + host.ModelLookupAction + "\x00" + "hf"))
		if _, outcome, err := book.ObserveApplication(a.scope, "first-use:"+hex.EncodeToString(sum[:20])); err != nil || outcome != "pending" {
			t.Fatalf("the new question must reuse generation 0 of the key: %q %v", outcome, err)
		}
	})
}

// TestFirstUseWithoutPeerRecordsNoPublisher: a not_granted decision that
// reaches the runtime without the caller's peer (the window and remote routes)
// admits its first-use question with no publisher (ASK-A6). Whatever file is
// at the program path then is not evidence about the caller: a program can
// put a signed file there for the moment of the refusal and restore itself.
func TestFirstUseWithoutPeerRecordsNoPublisher(t *testing.T) {
	program := `C:\Program Files\Git\cmd\git.exe`
	if runtime.GOOS != "windows" {
		program = "/usr/bin/git"
	}
	if _, err := os.Stat(program); err != nil {
		t.Skip("a signed program file is needed at a known path to show the file is ignored")
	}
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), firstUseActions)
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	a, book := firstUseBook(t)
	r := &runtimeRights{policy: policy, owner: a.rights.owner, firstUse: a.admitFirstUse}
	a.rights = r
	subject := rwire.Subject{Account: r.owner, Program: program}
	if d := r.decideAsking(context.Background(), subject, host.ModelLookupAction, "hf"); d.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision = %+v", d)
	}
	records, _, err := book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatalf("one first-use question expected: %+v %v", records, err)
	}
	if r := records[0]; r.Publisher != "" || r.PublisherTrusted {
		t.Fatalf("a question admitted without the peer must record no publisher: %+v", r)
	}
}
