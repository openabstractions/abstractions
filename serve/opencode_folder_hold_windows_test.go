//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

// Sweep 2026-11-26: the plugin re-sent RequestProject every 250 ms while the
// person's answer waited. The launcher now holds a pending request on its
// question's Observe, on the real asks host, and settles it on the answer.
func TestOpenCodeFolderRequestHoldsUntilTheAnswer(t *testing.T) {
	ctx := t.Context()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("opencode-folder-hold-%d", os.Getpid()))
	host, err := asksservice.Listen(endpoint, book)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.EnableOperator(func(context.Context, *identity.Peer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- host.Serve(context.Background()) }()
	t.Cleanup(func() {
		host.Close()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	s := &openCodeBoxSession{box: &box.Session{},
		questions: asksclient.NewWithTransport(listen.FrameClient{Endpoint: endpoint, Timeout: boxFolderHold + 5*time.Second}),
		operator:  asksclient.NewOperatorWithTransport(listen.FrameClient{Endpoint: endpoint})}
	now := time.Now().UTC()
	r := &openCodeFolderRequest{folder: `C:\fixture`, created: now, expires: now.Add(openCodeFolderWait),
		question: asksclient.ApplicationQuestion{RequestKey: "opencode-hold", Key: "download.reach", Slots: map[string]string{"host": "example.com"}}}
	asked, err := s.questions.AskContext(ctx, r.question)
	s.settleObservation(ctx, r, asked, err)
	if r.outcome != projectwire.ProjectOutcomePending || asked.Answer == nil {
		t.Fatal("the question was not pending", asked, err, r.message)
	}
	held := make(chan struct{})
	go func() { s.await(ctx, r); close(held) }()
	for book.Gate().Waiting() == 0 {
		select {
		case <-held:
			t.Fatal("the request was not held on its question", r.outcome, r.message)
		case <-ctx.Done():
			t.Fatal("the hold did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if decision, err := s.operator.AnswerQuestionContext(ctx, asked.Answer.ID, "refuse"); err != nil || decision.Outcome.String() != "answered" {
		t.Fatal(decision, err)
	}
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal("the answer did not end the hold")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.outcome != projectwire.ProjectOutcomeDenied || r.questionID != asked.Answer.ID {
		t.Fatal("the refused folder request", r.outcome, r.questionID, r.message)
	}
}
