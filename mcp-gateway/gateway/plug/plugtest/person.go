package plugtest

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// Question is one question a test expects its runtime to ask, as the
// question window shows it: Kind is the permission's action, or the
// question's key when it carries no permission; App is the asking app's
// name as the window shows it; Resource is the permission's resource, empty
// for a question without one. Answer is the option the test person picks,
// such as allow, not_now or never.
type Question struct {
	Kind, App, Resource, Answer string
}

func (q Question) String() string {
	return fmt.Sprintf("%s by %s on %q", q.Kind, q.App, q.Resource)
}

// started records the runtimes StartRuntime started in this test process,
// by endpoint. TestPerson answers only on these.
var started sync.Map // endpoint -> *exec.Cmd

// TestPerson plays the person at the question window of the runtime this
// test started at endpoint, for the rest of t. Each question the runtime
// asks is matched to one entry of expected by kind, app and resource and
// answered with its Answer through the same answer path the window uses. A
// question no entry names fails t and prints the question; an entry whose
// question never came fails t when it ends. It waits on the runtime's
// question changes and never polls. It refuses an endpoint StartRuntime did
// not start in this test process, so it never answers on a person's own
// OpenAbstractions.
func TestPerson(t TB, endpoint string, expected ...Question) {
	t.Helper()
	value, ok := started.Load(endpoint)
	if !ok {
		t.Fatalf("TestPerson answers only on a runtime this test started with StartRuntime; %s is not one", endpoint)
		return
	}
	cmd := value.(*exec.Cmd)
	if cmd.ProcessState != nil {
		t.Fatalf("TestPerson: the runtime this test started at %s has exited", endpoint)
		return
	}
	who, err := identity.Self()
	if err != nil {
		t.Fatalf("TestPerson: %v", err)
		return
	}
	machine := facade.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(cmd.Path))})
	person := &testPerson{t: t, machine: machine, expected: expected, seen: make([]bool, len(expected)), answered: map[string]bool{}}
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop()
		wg.Wait()
		for i, q := range expected {
			if !person.isSeen(i) {
				t.Errorf("TestPerson: the runtime never asked the expected question %s", q)
			}
		}
	})
	wg.Go(func() { person.watch(ctx) })
}

// TB is the part of testing.TB TestPerson uses.
type TB interface {
	Helper()
	Cleanup(func())
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
	Deadline() (time.Time, bool)
	Context() context.Context
}

type testPerson struct {
	t        TB
	machine  *facade.Machine
	expected []Question
	mu       sync.Mutex
	seen     []bool
	answered map[string]bool
	account  string
	rules    grants.RuleOperator
}

func (p *testPerson) isSeen(i int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen[i]
}

// waitMS is how long one observation waits: the test's remaining time, at
// most the longest wait the operator takes.
func (p *testPerson) waitMS() int64 {
	const longest = 30000
	deadline, ok := p.t.Deadline()
	if !ok {
		return longest
	}
	left := time.Until(deadline).Milliseconds()
	return max(0, min(left, longest))
}

func (p *testPerson) watch(ctx context.Context) {
	cursor := ""
	for ctx.Err() == nil {
		op, err := p.machine.ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			if ctx.Err() == nil {
				p.t.Errorf("TestPerson: the test runtime's questions cannot be read: %v", err)
			}
			return
		}
		page, err := op.ObserveContext(ctx, cursor, p.waitMS())
		if err != nil {
			if ctx.Err() == nil {
				p.t.Errorf("TestPerson: the test runtime's question changes cannot be read: %v", err)
			}
			return
		}
		cursor = page.Next
		for _, change := range page.Changes {
			if change.State != asksapi.OccurrenceStatePending || p.answered[string(change.ID)] {
				continue
			}
			p.answered[string(change.ID)] = true
			p.answer(ctx, op, change)
		}
	}
}

func (p *testPerson) answer(ctx context.Context, op *asksclient.Operator, change asksapi.OccurrenceChange) {
	id := string(change.ID)
	if change.Kind != asksapi.OccurrenceKindQuestion {
		p.t.Errorf("TestPerson: the runtime asked a %v %s that no expected question names", change.Kind, id)
		return
	}
	asker, err := op.ReadQuestionAskerContext(ctx, id)
	if err != nil {
		p.t.Errorf("TestPerson: question %s cannot be read: %v", id, err)
		return
	}
	record := asker.Details.Question.Question.Record
	if record == nil {
		p.t.Errorf("TestPerson: question %s has no record", id)
		return
	}
	asked := Question{Kind: record.Key, App: record.Asker}
	if permission := asker.Details.Permission; permission != nil && len(permission.Targets) > 0 {
		asked.Kind, asked.Resource = permission.Targets[0].Action, permission.Targets[0].Resource
	}
	match := -1
	p.mu.Lock()
	for i, q := range p.expected {
		if !p.seen[i] && q.Kind == asked.Kind && q.App == asked.App && q.Resource == asked.Resource {
			match, p.seen[i] = i, true
			break
		}
	}
	p.mu.Unlock()
	if match < 0 {
		p.t.Errorf("TestPerson: unexpected question %s\n%s\noptions: %s", asked, record.Text, strings.Join(record.Options, ", "))
		return
	}
	option := p.expected[match].Answer
	if p.rules == nil {
		caller, err := p.machine.ObserveCaller(ctx)
		if err == nil {
			p.rules, err = p.machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		}
		if err != nil {
			p.t.Errorf("TestPerson: question %s cannot be answered: %v", asked, err)
			return
		}
		p.account = caller.Account
	}
	result, err := grants.AnswerQuestion(ctx, op, p.rules, p.account, id, option)
	if err != nil {
		p.t.Errorf("TestPerson: answering %s with %s: %v", asked, option, err)
		return
	}
	p.t.Logf("TestPerson: %s answered %s (%s)", asked, option, result.Decision.Outcome)
}
