package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	lend "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend"
)

// newLendingTestProvider builds a runtimeProviders holding one on-demand
// lending declaration, without launching any real process: the supervisor's
// readiness is driven directly by the test through s.set, exactly as a real
// probe would drive it after a launch.
func newLendingTestProvider(t *testing.T, name string) (*runtimeProviders, *providerSupervisor) {
	t.Helper()
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(error) {}}
	f := providerFile{Declaration: providerDeclaration{Name: name, Program: "unused", Endpoint: "oa-test-lend-" + name,
		Transport: transportNative, Contracts: []string{storageLending}, Activation: wire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s
	return p, s
}

// activated reports whether the supervisor's on-demand launch was asked for,
// without s.run ever having been started (these tests drive readiness
// directly, so activate's usual effect of starting supervision is unused).
func activated(s *providerSupervisor) bool {
	select {
	case <-s.wanted:
		return true
	default:
		return false
	}
}

// A provider already ready costs the first call nothing beyond the transport
// build: FAC-R8's "a provider that is ready costs a resolution nothing beyond
// the description read."
func TestLendingProviderFastReadySucceedsFirstCall(t *testing.T) {
	p, s := newLendingTestProvider(t, "fast")
	s.set(wire.DeclarationReadinessReady, "")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, reason := p.lendingProvider(ctx)
	if client == nil || reason != "" {
		t.Fatalf("fast provider: client=%v reason=%q", client, reason)
	}
}

// FAC-R8: the first resolution that launches an on-demand provider waits for
// its readiness inside the caller's own deadline. A caller whose deadline
// passes first reads unavailable with reason activating:<name>, the launch
// continues, and the next call finds the provider ready.
func TestLendingProviderActivatingThenReadyOnLaterCall(t *testing.T) {
	p, s := newLendingTestProvider(t, "slow")

	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	client, reason := p.lendingProvider(shortCtx)
	if client != nil || reason != "activating:slow" {
		t.Fatalf("first call under a short deadline: client=%v reason=%q, want activating:slow", client, reason)
	}
	if !activated(s) {
		t.Fatalf("the launch was not activated")
	}

	// The launch keeps running in the background; a later call with room to
	// wait finds it ready.
	// The provider becomes ready while the later call waits, simulating a
	// slow-starting on-demand provider. Readiness comes only after the first
	// answer, which a loaded machine can delay past any fixed sleep.
	go func() {
		time.Sleep(150 * time.Millisecond)
		s.set(wire.DeclarationReadinessReady, "")
	}()
	laterCtx, cancel2 := runtimeTestContext(t, context.Background())
	defer cancel2()
	client, reason = p.lendingProvider(laterCtx)
	if client == nil || reason != "" {
		t.Fatalf("later call: client=%v reason=%q", client, reason)
	}
}

func TestLendingProviderWithoutDeadlineWaitsForItsReadyEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s := newLendingTestProvider(t, "slow")
		type admission struct {
			client *lend.LendingClient
			reason string
		}
		result := make(chan admission, 1)
		go func() {
			client, reason := p.lendingProvider(t.Context())
			result <- admission{client, reason}
		}()
		<-s.wanted
		const pastFormerCeiling = 31 * time.Second
		time.Sleep(pastFormerCeiling)
		synctest.Wait()
		select {
		case got := <-result:
			t.Fatalf("lending ended before any launch outcome: %+v", got)
		default:
		}
		s.set(wire.DeclarationReadinessReady, "")
		if got := <-result; got.client == nil || got.reason != "" {
			t.Fatalf("ready lending provider: %+v", got)
		}
	})
}

func TestAttachedLendingWaitUsesTheCallerDeadlineWithoutLaunching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s := newLendingTestProvider(t, "attached")
		s.file.Declaration.Activation = wire.ActivationAttach.String()
		s.set(wire.DeclarationReadinessUnreachable, "describe: temporarily unavailable")
		if client, reason := p.lendingProvider(t.Context()); client != nil || reason != "not_ready" {
			t.Fatalf("deadline-free attached reading: client=%v reason=%q", client, reason)
		}
		const observerBudget = time.Second
		ctx, cancel := context.WithTimeout(t.Context(), observerBudget)
		defer cancel()
		result := make(chan string, 1)
		go func() {
			_, reason := p.lendingProvider(ctx)
			result <- reason
		}()
		synctest.Wait()
		select {
		case reason := <-result:
			t.Fatalf("transient attached probe ended the wait: %q", reason)
		default:
		}
		if s.setAttachedProbe(wire.DeclarationReadinessReady, "", "", providerEndpointReading{}) {
			p.notify("test event runtime_lending_test 13")
		}
		if reason := <-result; reason != "" || activated(s) || s.activation != nil {
			t.Fatalf("attached reading: reason=%q requested launch=%v", reason, activated(s))
		}
	})
}

// The lending wait reads the declarations again on every pass: a declaration
// withdrawn while a call waits for its first readiness ends the wait with the
// none-declared reason.
func TestLendingProviderDeclarationRemovedDuringWait(t *testing.T) {
	p, s := newLendingTestProvider(t, "withdrawn")
	go func() {
		time.Sleep(50 * time.Millisecond)
		// The registry's own withdrawal: drop the supervisor, then notify.
		p.mu.Lock()
		delete(p.supervisors, "withdrawn")
		p.mu.Unlock()
		p.notify("test event runtime_lending_test 14")
	}()

	start := time.Now()
	client, reason := p.lendingProvider(context.Background())
	elapsed := time.Since(start)
	if client != nil || reason != "no lending provider is declared and ready" {
		t.Fatalf("withdrawn provider: client=%v reason=%q, want the none-declared reason", client, reason)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("the wait outlived the withdrawal: %v", elapsed)
	}
	if !activated(s) {
		t.Fatalf("the launch was not activated before the withdrawal")
	}
}

// lendingQuestions lists the first-use questions book holds about lending.
func lendingQuestions(t *testing.T, book *asks.Book) []asks.Record {
	t.Helper()
	records, _, err := book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	var lending []asks.Record
	for _, q := range records {
		if _, action, _, ok := asks.FirstUse(q.Key, q.About, q.Text); ok && action == ActionLend {
			lending = append(lending, q)
		}
	}
	return lending
}

// TestLendNotGrantedAdmitsAFirstUseQuestion: a lend refused for want of a
// rule admits the runtime's first-use question about the engine (VISION
// 2026-09-22, research/model-bridge/DECISION.md rule 3); listing the ledger
// admits none. A lend that reaches the decision without the caller's peer
// records no publisher (ASK-A6).
func TestLendNotGrantedAdmitsAFirstUseQuestion(t *testing.T) {
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), firstUseActions)
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	a, book := firstUseBook(t)
	r := &runtimeRights{policy: policy, owner: a.rights.owner, firstUse: a.admitFirstUse}
	a.rights = r
	l := &runtimeLending{rights: r}
	caller := inference.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "lender.exe")}
	if page := l.Lends(context.Background(), caller, "", 16); len(lendingQuestions(t, book)) != 0 {
		t.Fatalf("listing admitted a question: %+v", page)
	}
	if result := l.Lend(context.Background(), caller, "hf", "object", "lmstudio", false); result.Outcome != lend.LendOutcomeNotPermitted {
		t.Fatalf("lend without a rule: %+v", result)
	}
	questions := lendingQuestions(t, book)
	if len(questions) != 1 || questions[0].About != expectedSubjectProgram(caller.Program) || !strings.HasSuffix(questions[0].Text, " on "+ResourceEngine("lmstudio")) {
		t.Fatalf("one lend question about %s expected: %+v", caller.Program, questions)
	}
	if q := questions[0]; q.Publisher != "" || q.PublisherTrusted {
		t.Fatalf("a lend decided without a peer recorded publisher %q trusted=%v", q.Publisher, q.PublisherTrusted)
	}
}

// TestLendFirstUseRecordsTheCallersPublisher: a signed program that opens the
// runtime's lending pipe itself and is refused a lend gets a first-use
// question naming its publisher, read from the code of the peer the pipe
// bound (ASK-A6).
func TestLendFirstUseRecordsTheCallersPublisher(t *testing.T) {
	pythonExe, pythonArgs, program, want := signedPythonPublisher(t)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), firstUseActions)
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	a, book := firstUseBook(t)
	r := &runtimeRights{policy: policy, owner: account.Uid, firstUse: a.admitFirstUse}
	endpoint := fmt.Sprintf(`\\.\pipe\oa-lend-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	h, err := listenLending(endpoint, &runtimeLending{rights: r}, r.owner, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- h.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-served })

	var capture frameCapture
	lend.NewLendingClient(&capture).Lend("hf", "object", "lmstudio", false)
	capture.reply = runPipePython(t, pythonExe, pythonArgs, endpoint, capture.frame)
	if result, err := lend.NewLendingClient(&capture).Lend("hf", "object", "lmstudio", false); err != nil || result.Outcome != lend.LendOutcomeNotPermitted {
		t.Fatalf("lend from python: %+v %v", result, err)
	}
	questions := lendingQuestions(t, book)
	if len(questions) != 1 || !oasetup.SamePrograms(questions[0].About, program) {
		t.Fatalf("one lend question about %s expected: %+v", program, questions)
	}
	if q := questions[0]; q.Publisher != want.Subject || q.PublisherTrusted != want.Trusted {
		t.Fatalf("the lend question must carry publisher %+v: %+v", want, q)
	}
}
