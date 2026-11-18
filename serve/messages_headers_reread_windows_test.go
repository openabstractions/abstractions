//go:build windows

package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Every held headers wait rereads its inbox and rechecks the caller's
// admission under the directory lock; ten rereads a second for each of about
// 40 chats cost two cores and slowed every listing. Thirty receiving chats
// here each hold a headers wait: their admission checks stay at one reread a
// second each, and a sender still lists and prepares through the runtime
// Messages service.
func TestMessagesManyWaitingChatsKeepListingAndPrepareFast(t *testing.T) {
	r := newRoutingRun(t)
	var contexts []string
	for i := range 30 {
		_, c := r.open(fmt.Sprintf("waiting-%d", i), fmt.Sprintf("Waiting %d", i))
		contexts = append(contexts, c)
	}
	var checks atomic.Int64
	r.f.run.d.agentStamp = func(program string) (applicationAgentStamp, error) {
		checks.Add(1)
		return readApplicationAgentStamp(program)
	}
	ctx, cancel := context.WithCancel(r.f.run.ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	for _, c := range contexts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receiver := &messagesReceiver{host: r.f.other.host, call: r.f.other.call, ctx: ctx}
			for ctx.Err() == nil {
				page := receiver.headersWait(c, "", 0)
				if page.Outcome != msg.OutcomePage {
					t.Error("headers read", c, page.Outcome)
					return
				}
				receiver.headersWait(c, page.Revision, 30000)
			}
		}()
	}
	time.Sleep(time.Second)
	start, began := checks.Load(), time.Now()
	time.Sleep(3 * time.Second)
	rate := float64(checks.Load()-start) / time.Since(began).Seconds()
	// One reread a second per wait checks admission twice (its read and its
	// recheck); the inbox watch adds one check a second.
	if limit := float64(2*len(contexts) + 10); rate > limit {
		t.Fatalf("%d held headers waits checked admission %.0f times a second; want at most %.0f", len(contexts), rate, limit)
	}
	began = time.Now()
	whole, _ := r.f.reader.inboxesListWhole(true)
	listed := time.Since(began)
	if whole.Outcome != msg.OutcomePage || len(whole.Inboxes) < len(contexts) {
		t.Fatal("listing", whole.Outcome, len(whole.Inboxes))
	}
	began = time.Now()
	prepared := r.prepare("")
	took := time.Since(began)
	// Many live chats: a program-only Prepare lists them and sends nothing.
	if prepared.Outcome != msg.OutcomeInvalid || prepared.Reason != messageChatRequired || prepared.SendRequest != nil || len(prepared.Choices) == 0 {
		t.Fatal("prepare", prepared)
	}
	// The admission-check rate above is the cost the held waits add; the
	// listing and Prepare times depend on the machine and are logged.
	t.Logf("checks=%.0f/s listing=%v prepare=%v", rate, listed, took)
}
