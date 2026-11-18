package main

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// wokenTurnPage is a chat whose turn, woken by wake key "w1", has read its
// page: the store holds the accepted messages, and a Wait answered the
// turn's process with the live page.
type wokenTurnPage struct {
	t       *testing.T
	s       *messageStore
	h       *applicationsHost
	sender  messageActor
	request msg.SendRequest
	turn    identity.Process
	keys    []string
	cursor  string
}

func newWokenTurnPage(t *testing.T, messages int) *wokenTurnPage {
	return newWokenTurnPageOf(t, messages, msg.KindNote)
}

func newWokenTurnPageOf(t *testing.T, messages int, kind msg.Kind) *wokenTurnPage {
	s, now, sender, request := messagesStoreFixture(t)
	request.Kind = kind
	if kind == msg.KindQuestion {
		request.AnswerByUnixMs = request.ExpiresUnixMs
	}
	ctx := context.Background()
	p := &wokenTurnPage{t: t, s: s, h: &applicationsHost{messages: s, ctx: ctx}, sender: sender, request: request,
		turn: identity.Process{PID: 61, StartTime: now.Add(-time.Minute), Generation: 1}}
	for i := range messages {
		request.IdempotencyKey, request.Body = fmt.Sprintf("key-%d", i), fmt.Sprintf("body %d", i)
		if out := s.accept(ctx, sender, "receiver", request, false, ""); out.Outcome != msg.OutcomeSent {
			t.Fatal(out)
		}
		p.keys = append(p.keys, s.key(sender, request.IdempotencyKey))
	}
	owner := messageDeliveryOwner("s", "i", p.turn)
	allowed := messagesPermitted(t, s, sender, "receiver", request.Context)
	page, _ := s.deliveryPage(ctx, sender.Account, "receiver", request.Context, owner, "", true, allowed, nil)
	if page.Outcome != msg.OutcomePage || len(page.Messages) == 0 {
		t.Fatal(page)
	}
	s.markAnswered(ctx, sender.Account, "receiver", request.Context, page.Cursor, owner)
	p.cursor = page.Cursor
	return p
}

// declare is the turn's TurnWake with "w1" while its start runs: it
// records the cursor of the page answered to process at that moment.
func (p *wokenTurnPage) declare(process identity.Process) {
	owner := messageOwnerProcess(process)
	cursor := p.s.answeredCursor(context.Background(), p.sender.Account, "receiver", p.request.Context, owner)
	p.h.wokenTurnOwners.Store("w1", wokenTurnOwner{actor: messageActor{Account: p.sender.Account, Program: "receiver", Context: p.request.Context}, process: owner, cursor: cursor})
}

// end ends the woken turn as turnEnd reports.
func (p *wokenTurnPage) end(turnEnd func(context.Context) bool) {
	p.h.finishWokenTurn(turnEnd, "w1", p.request.ExpiresUnixMs)
}

func (p *wokenTurnPage) acked() int {
	n := 0
	for _, key := range p.keys {
		record, err := p.s.readRecord(context.Background(), key)
		if err != nil || record == nil {
			p.t.Fatal(record, err)
		}
		if record.Acked {
			n++
		}
	}
	return n
}

// offeredAgain reports that a Wait of another process gets the page again.
func (p *wokenTurnPage) offeredAgain() bool {
	other := messageDeliveryOwner("s", "j", identity.Process{PID: 62, StartTime: p.turn.StartTime.Add(time.Second), Generation: 1})
	allowed := messagesPermitted(p.t, p.s, p.sender, "receiver", p.request.Context)
	page, _ := p.s.deliveryPage(context.Background(), p.sender.Account, "receiver", p.request.Context, other, "", true, allowed, nil)
	return len(page.Messages) > 0
}

func succeeded(context.Context) bool { return true }

// A woken turn that ended with success reads its page: the runtime commits
// it without the turn's next Wait.
func TestWokenTurnThatEndsWellReadsItsPage(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	p.declare(p.turn)
	p.end(succeeded)
	if p.acked() != 2 || p.offeredAgain() {
		t.Fatalf("%d of 2 acknowledged after a turn that ended well", p.acked())
	}
}

// A turn that stopped at its spending limit ended with no success: its page
// is offered again.
func TestWokenTurnAtItsSpendingLimitOffersThePageAgain(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	p.declare(p.turn)
	p.end(func(context.Context) bool { return false })
	if p.acked() != 0 || !p.offeredAgain() {
		t.Fatalf("%d acknowledged after a turn with no success", p.acked())
	}
}

// A turn killed, or still running when the wait for it ends, commits
// nothing.
func TestKilledOrTimedOutWokenTurnOffersThePageAgain(t *testing.T) {
	p := newWokenTurnPage(t, 1)
	p.declare(p.turn)
	p.h.finishWokenTurn(func(ctx context.Context) bool { <-ctx.Done(); return false }, "w1", 0)
	if p.acked() != 0 || !p.offeredAgain() {
		t.Fatal("a timed-out turn's page was committed")
	}
}

// Of eleven messages due, the page holds ten; only those ten are read, and
// the eleventh keeps its start.
func TestMessagesOutsideThePageKeepTheirStart(t *testing.T) {
	p := newWokenTurnPage(t, 11)
	p.declare(p.turn)
	p.end(succeeded)
	if got := p.acked(); got != 10 {
		t.Fatalf("%d of 11 acknowledged, want the page's 10", got)
	}
	if record, err := p.s.readRecord(context.Background(), p.keys[10]); err != nil || record.Acked || !p.offeredAgain() {
		t.Fatal("the message outside the page was read", err)
	}
}

// After a runtime restart the new runtime knows no inbox that declared the
// wake: a turn that ended well commits nothing, and so does a declaration by
// a process the page was not answered to.
func TestRestartDuringAWokenTurnOffersThePageAgain(t *testing.T) {
	p := newWokenTurnPage(t, 1)
	p.end(succeeded)
	if p.acked() != 0 {
		t.Fatal("a page committed with no declaring inbox")
	}
	p.declare(identity.Process{PID: 99, StartTime: p.turn.StartTime, Generation: 1})
	p.end(succeeded)
	if p.acked() != 0 || !p.offeredAgain() {
		t.Fatal("a page committed for another process's declaration")
	}
}

// reply is the turn's reply to the message with key, as its own record.
func (p *wokenTurnPage) reply(key string) string {
	ctx := context.Background()
	question, err := p.s.readRecord(ctx, key)
	if err != nil || question == nil {
		p.t.Fatal(question, err)
	}
	replier := messageActor{Account: p.sender.Account, Program: "receiver", Application: "receiver", Context: p.request.Context}
	reply := msg.SendRequest{To: "app:" + p.sender.Application, Context: p.sender.Context, Kind: msg.KindReply, Subject: "answer", Body: "answer", IdempotencyKey: "answer-" + question.ID, ExpiresUnixMs: p.request.ExpiresUnixMs, ReplyTo: question.ID}
	accepted := p.s.acceptReply(ctx, replier, p.sender.Program, reply, false, question.ContextID, &messageReplyTarget{key: key, token: question.Token, operation: "complete"})
	if accepted.Outcome != msg.OutcomeSent {
		p.t.Fatal(accepted)
	}
	r, replyKey, err := p.s.readByID(ctx, accepted.MessageID)
	if err != nil || r == nil {
		p.t.Fatal(r, err)
	}
	if err := p.s.completeReply(ctx, r, replyKey); err != nil {
		p.t.Fatal(err)
	}
	return replyKey
}

func (p *wokenTurnPage) isAcked(key string) bool {
	record, err := p.s.readRecord(context.Background(), key)
	if err != nil || record == nil {
		p.t.Fatal(record, err)
	}
	return record.Acked
}

// A reply to one question of the page answers that question alone: the
// other is read only by the page, at the end of a turn that ended well, and
// the reply stays a record of its own.
func TestReplyToOneMessageChangesNothingForTheOthers(t *testing.T) {
	t.Run("turn_without_success", func(t *testing.T) {
		p := newWokenTurnPageOf(t, 2, msg.KindQuestion)
		p.declare(p.turn)
		p.reply(p.keys[0])
		p.end(func(context.Context) bool { return false })
		if !p.isAcked(p.keys[0]) || p.isAcked(p.keys[1]) || !p.offeredAgain() {
			t.Fatal("a reply to one question changed the other's delivery")
		}
	})
	t.Run("turn_that_ends_well", func(t *testing.T) {
		p := newWokenTurnPageOf(t, 2, msg.KindQuestion)
		p.declare(p.turn)
		replyKey := p.reply(p.keys[0])
		p.end(succeeded)
		if p.acked() != 2 || p.offeredAgain() {
			t.Fatalf("%d of 2 acknowledged after a turn that ended well", p.acked())
		}
		if replyKey == p.keys[0] || replyKey == p.keys[1] || p.isAcked(replyKey) {
			t.Fatal("the reply is not a record of its own")
		}
	})
}

// When a second, different process of the chat declares the woken turn's
// wake first, the key becomes a conflict: neither live page is committed,
// and the page is offered again.
func TestWakeDeclaredByTwoProcessesReadsNoPage(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	other := identity.Process{PID: 63, StartTime: p.turn.StartTime.Add(2 * time.Second), Generation: 1}
	otherOwner := messageDeliveryOwner("s", "k", other)
	allowed := messagesPermitted(t, p.s, p.sender, "receiver", p.request.Context)
	page, _ := p.s.deliveryPage(context.Background(), p.sender.Account, "receiver", p.request.Context, otherOwner, "", true, allowed, nil)
	if len(page.Messages) == 0 {
		t.Fatal("the other process got no page")
	}
	p.s.markAnswered(context.Background(), p.sender.Account, "receiver", p.request.Context, page.Cursor, otherOwner)
	p.h.wokenTurnOwners.Store("w1", wokenTurnOwner{})
	actor := messageActor{Account: p.sender.Account, Program: "receiver", Context: p.request.Context}
	p.h.declareWokenTurnOwner("w1", wokenTurnOwner{actor: actor, process: messageOwnerProcess(other)})
	p.h.declareWokenTurnOwner("w1", wokenTurnOwner{actor: actor, process: messageOwnerProcess(p.turn)})
	p.end(succeeded)
	if p.acked() != 0 || !p.offeredAgain() {
		t.Fatalf("%d acknowledged after two processes declared the wake", p.acked())
	}
}

// read is the turn's next Wait after the page under after: it acknowledges
// that page and answers the turn's process with a page of n new messages.
func (p *wokenTurnPage) read(after string, n int) {
	ctx := context.Background()
	request := p.request
	for i := range n {
		request.IdempotencyKey, request.Body = fmt.Sprintf("later-%d-%d", len(p.keys), i), "later"
		if out := p.s.accept(ctx, p.sender, "receiver", request, false, ""); out.Outcome != msg.OutcomeSent {
			p.t.Fatal(out)
		}
		p.keys = append(p.keys, p.s.key(p.sender, request.IdempotencyKey))
	}
	owner := messageDeliveryOwner("s", "i", p.turn)
	allowed := messagesPermitted(p.t, p.s, p.sender, "receiver", p.request.Context)
	page, _ := p.s.deliveryPage(ctx, p.sender.Account, "receiver", p.request.Context, owner, after, true, allowed, nil)
	if page.Outcome != msg.OutcomePage || len(page.Messages) != n {
		p.t.Fatal(page)
	}
	p.s.markAnswered(ctx, p.sender.Account, "receiver", p.request.Context, page.Cursor, owner)
	p.cursor = page.Cursor
}

// redeclare is the turn's TurnWake with "w1" after a later hand-out.
func (p *wokenTurnPage) redeclare() {
	owner := messageOwnerProcess(p.turn)
	cursor := p.s.answeredCursor(context.Background(), p.sender.Account, "receiver", p.request.Context, owner)
	p.h.declareWokenTurnOwner("w1", wokenTurnOwner{actor: messageActor{Account: p.sender.Account, Program: "receiver", Context: p.request.Context}, process: owner, cursor: cursor})
}

// Two reads, both shown: the second Wait acknowledged the first page, the
// second declaration moves the cursor, and the second page is read at the
// turn's good end.
func TestWokenTurnSecondReadCommitsItsPage(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	p.declare(p.turn)
	p.read(p.cursor, 1)
	p.redeclare()
	p.end(succeeded)
	if p.acked() != 3 || p.offeredAgain() {
		t.Fatalf("%d of 3 acknowledged after two shown pages", p.acked())
	}
}

// A page answered to the turn's process after its last declaration was
// never handed to the model: the turn's good end leaves it unread, and it is
// offered again.
func TestWokenTurnUnshownPageStaysUnread(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	p.declare(p.turn)
	p.read(p.cursor, 1)
	p.end(succeeded)
	if p.isAcked(p.keys[2]) || !p.offeredAgain() {
		t.Fatal("a page the model was never shown was read")
	}
}

// declareFrom is the turn's TurnWake with "w1" from a process whose launchers
// read as lineage, for a wake that began at began and launched launched.
func (p *wokenTurnPage) declareFrom(lineage wokenTurnLineage, began time.Time, launched identity.Process) {
	p.h.beginWokenTurn("w1", began)
	p.h.noteWokenTurnLaunch("w1", launched)
	owner := messageOwnerProcess(p.turn)
	cursor := p.s.answeredCursor(context.Background(), p.sender.Account, "receiver", p.request.Context, owner)
	p.h.declareWokenTurnOwner("w1", wokenTurnOwner{actor: messageActor{Account: p.sender.Account, Program: "receiver", Context: p.request.Context}, process: owner, cursor: cursor, lineage: lineage})
}

func launcherChain(processes ...identity.Process) string {
	chain := ""
	for _, process := range processes {
		chain += messageOwnerProcess(identity.Process{PID: process.PID, StartTime: process.StartTime}) + ";"
	}
	return chain
}

// A helper the woken program started declares the wake, and its page is read.
func TestWokenTurnDeclaredByTheLaunchedProgramsHelperReadsItsPage(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	began := p.turn.StartTime.Add(-time.Second)
	launched := identity.Process{PID: 70, StartTime: began.Add(time.Millisecond)}
	shell := identity.Process{PID: 71, StartTime: began.Add(2 * time.Millisecond)}
	p.declareFrom(wokenTurnLineage{read: true, chain: launcherChain(shell, launched), top: launched}, began, launched)
	p.end(succeeded)
	if p.acked() != 2 {
		t.Fatalf("%d of 2 acknowledged for the launched program's helper", p.acked())
	}
}

// A declarer whose launcher has exited, or whose launcher's launcher has
// exited, still declares the wake: a chain that ends early proves no other
// origin.
func TestWokenTurnDeclaredThroughExitedLaunchersReadsItsPage(t *testing.T) {
	for _, depth := range []int{1, 2} {
		t.Run(strconv.Itoa(depth)+" exited", func(t *testing.T) {
			p := newWokenTurnPage(t, 2)
			began := p.turn.StartTime.Add(-time.Second)
			launched := identity.Process{PID: 70, StartTime: began.Add(time.Millisecond)}
			program := identity.Process{PID: 72, StartTime: began.Add(3 * time.Millisecond)}
			lineage := wokenTurnLineage{read: true, top: p.turn}
			if depth == 2 {
				lineage.chain, lineage.top = launcherChain(program), program
			}
			p.declareFrom(lineage, began, launched)
			p.end(succeeded)
			if p.acked() != 2 {
				t.Fatalf("%d of 2 acknowledged through %d exited launchers", p.acked(), depth)
			}
		})
	}
}

// Another program of the account whose complete chain of launchers leads
// elsewhere declares the wake and reads no page: the messages stay unread
// and are offered again.
func TestWokenTurnDeclaredByAForeignProgramReadsNoPage(t *testing.T) {
	p := newWokenTurnPage(t, 2)
	began := p.turn.StartTime.Add(-time.Second)
	launched := identity.Process{PID: 70, StartTime: began.Add(time.Millisecond)}
	terminal := identity.Process{PID: 80, StartTime: began.Add(-time.Hour)}
	program := identity.Process{PID: 81, StartTime: began.Add(time.Minute)}
	p.declareFrom(wokenTurnLineage{read: true, chain: launcherChain(program, terminal), top: terminal, complete: true}, began, launched)
	p.end(succeeded)
	if p.acked() != 0 || !p.offeredAgain() {
		t.Fatalf("%d acknowledged after a foreign program declared the wake", p.acked())
	}
}
