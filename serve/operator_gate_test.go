package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	identity "github.com/openabstractions/abstraction-identity"
)

// The command line's rotate of a saved key raises one rights.change question
// naming the command line and is refused; after Allow the identical call
// rotates once, and a third identical call asks again. The Panel's rotate
// applies with no question.
func TestCommandLineKeyRotationWaitsForThePerson(t *testing.T) {
	c, r := changeGateUnit(t, true)
	cli := filepath.Join(t.TempDir(), "openabstractions.exe")
	r.operators = append(r.operators, cli)
	panel := false
	r.operatorDirect = func(*identity.Peer) bool { return panel }
	creds := &runtimeCredentials{runtimeRights: r}
	peer := &identity.Peer{}
	who := cwire.Subject{Account: r.owner, Program: cli}
	request := rotateRequestFixture("openai", "secret")
	rotate := func() (bool, string) {
		return creds.operatorGate(context.Background(), peer, who, "Rotate", credentials.ActionSecretRotate, request, "openai")
	}
	pendingQuestions := func() []asks.Record {
		records, _, err := c.asks.book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		var open []asks.Record
		for _, q := range records {
			if q.Pending() {
				open = append(open, q)
			}
		}
		return open
	}
	ok, question := rotate()
	if ok || question == "" {
		t.Fatalf("the command line's rotate applied or named no question: %v %q", ok, question)
	}
	if again, joined := rotate(); again || joined != question {
		t.Fatalf("a repeated rotate did not join the question: %v %q", again, joined)
	}
	open := pendingQuestions()
	if len(open) != 1 || open[0].Key != asks.RightsChangeKey || !strings.Contains(open[0].Text, "rotate the saved key 'openai'") {
		t.Fatalf("pending questions %+v", open)
	}
	if _, _, err := c.asks.book.AnswerApplication(question, "allow"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for {
		if ok, _ := rotate(); ok {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the identical call after Allow did not apply")
		case <-time.After(questionPoll):
		}
	}
	if ok, third := rotate(); ok || third == "" || third == question {
		t.Fatalf("a third identical call applied or did not ask again: %v %q", ok, third)
	}
	panel = true
	if ok, q := rotate(); !ok || q != "" {
		t.Fatalf("the Panel's rotate was held: %q", q)
	}
}

func rotateRequestFixture(name, secret string) []byte {
	return []byte(name + "\x00" + secret)
}
