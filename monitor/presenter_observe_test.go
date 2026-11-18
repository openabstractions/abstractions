package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/probe"
	"github.com/openabstractions/abstraction-identity/listen"
)

// asksCalls records each asks method a client calls over the trayTestBook
// runtime's asks endpoint, in order.
type asksCalls struct {
	mu        sync.Mutex
	methods   []string
	called    chan struct{}
	transport listen.FrameClient
}

var asksMethodPattern = regexp.MustCompile(`"method":\s*"([A-Za-z]+)"`)

// countedAsksTransport dials the trayTestBook runtime's asks endpoint and
// records the method of every request written to it.
func countedAsksTransport(t *testing.T) *asksCalls {
	t.Helper()
	calls := &asksCalls{called: make(chan struct{}, 64)}
	endpoint := listen.Endpoint(fmt.Sprintf("tray-asks-%d", os.Getpid()))
	calls.transport = listen.FrameClient{Endpoint: endpoint, Dialer: func(ctx context.Context, name string) (net.Conn, error) {
		conn, err := listen.Dial(name)
		if err != nil {
			return nil, err
		}
		return &countedConn{Conn: conn, calls: calls}, nil
	}}
	return calls
}

type countedConn struct {
	net.Conn
	calls *asksCalls
}

func (c *countedConn) Write(p []byte) (int, error) {
	if match := asksMethodPattern.FindSubmatch(p); match != nil {
		c.calls.mu.Lock()
		c.calls.methods = append(c.calls.methods, string(match[1]))
		c.calls.mu.Unlock()
		select {
		case c.calls.called <- struct{}{}:
		default:
		}
	}
	return c.Conn.Write(p)
}

// count is how many recorded calls have a method name starting with prefix.
func (c *asksCalls) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, method := range c.methods {
		if strings.HasPrefix(method, prefix) {
			n++
		}
	}
	return n
}

// awaitCount waits until count(prefix) reaches n or the test's context ends.
func (c *asksCalls) awaitCount(t *testing.T, prefix string, n int) {
	t.Helper()
	for c.count(prefix) < n {
		select {
		case <-c.called:
		case <-t.Context().Done():
			t.Fatalf("waited for %d %s calls: %v", n, prefix, c.methods)
		}
	}
}

// With the real asks host, a question answered elsewhere closes its open
// prompt on the observed change. The open prompt reads the question again
// only after that change.
func TestOpenPromptClosesOnAnswerObservedElsewhere(t *testing.T) {
	book, elsewhere := trayTestBook(t)
	id := ask(t, book, "answered-elsewhere", `C:\apps\one.exe`, "abstraction.model/lookup", "hf")
	calls := countedAsksTransport(t)
	operator := askclient.NewOperatorWithTransport(calls.transport)
	read, err := operator.ReadAttributedQuestionContext(t.Context(), id)
	if err != nil || read.Question.Record == nil {
		t.Fatal(read, err)
	}
	rules := &fakeRules{}
	surface := &fakeSurface{block: true, dismissed: make(chan struct{})}
	presenter := &questionPresenter{session: unlockedSession(), surface: surface, account: probe.Self().Account,
		operator: func(context.Context) (presenterOperator, error) { return operator, nil },
		rules:    func() grants.RuleOperator { return rules }}
	var readsAtOpen int
	surface.during = func() {
		// The prompt waits on its feed: the second Observe is the wait.
		calls.awaitCount(t, "Observe", 2)
		readsAtOpen = calls.count("Read")
		if decision, err := elsewhere.AnswerQuestionIfPendingContext(t.Context(), id, "refuse"); err != nil || decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
			t.Errorf("answer elsewhere: %+v %v", decision, err)
		}
	}
	result := presenter.present(t.Context(), *read.Question.Record)
	if result.Outcome != presentStale || !result.ClosedElsewhere || len(rules.edits) != 0 {
		t.Fatalf("the prompt answered elsewhere must close with nothing sent: %+v", result)
	}
	if calls.count("Read") <= readsAtOpen {
		t.Fatalf("the prompt closed without reading the changed question: %v", calls.methods)
	}
	if calls.count("List") != 0 {
		t.Fatalf("the open prompt listed the book: %v", calls.methods)
	}
}
