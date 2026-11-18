//go:build oa_identitytest && windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// senderUpdate is an unsigned agent app in the person's folder with a
// message it sent to itself waiting in the queue, and the path's permit for
// that message.
type senderUpdate struct {
	*personFolderUpdate
	host  *applicationsHost
	key   string
	moved chan rwire.Subject
}

func newSenderUpdate(t *testing.T) *senderUpdate {
	t.Helper()
	u := &senderUpdate{personFolderUpdate: newPersonFolderUpdate(t, nil), moved: make(chan rwire.Subject, 8)}
	r := u.run.f.a.rights
	r.policy.PinMoved = r.pinMoves.moved
	t.Cleanup(r.pinMoves.follow(func(s rwire.Subject) { u.moved <- s }))
	if err := r.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(u.subject, ActionApplicationMessage, "app:"+fixturePanelApp, true); err != nil {
		t.Fatal(err)
	}
	if pin, err := r.policy.ProgramPinImage(u.run.ctx, u.subject); err != nil || pin != buildSHA(u.builds["n"]) {
		t.Fatalf("pin %q, %v; want the connected build", pin, err)
	}
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	u.host = &applicationsHost{directory: u.run.d, messages: store, messageRights: r}
	u.key = u.send(t, u.program, "kept", "hello")
	return u
}

// send queues body for the app from observed, one of the app's programs.
func (u *senderUpdate) send(t *testing.T, observed, idempotency, body string) string {
	t.Helper()
	store := u.host.messages
	actor := messageActor{Account: u.subject.Account, Program: u.program, ObservedProgram: observed, Application: fixturePanelApp, Context: "source"}
	request := msg.SendRequest{To: "app:" + fixturePanelApp, Context: "destination", Kind: msg.KindNote, Body: body, IdempotencyKey: idempotency,
		ExpiresUnixMs: time.Now().UnixMilli() + messagePrepareDefaultTTLMs}
	sent := store.accept(u.run.ctx, actor, u.program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatalf("send: %+v", sent)
	}
	_, key, err := store.readByID(u.run.ctx, sent.MessageID)
	if err != nil || key == "" {
		t.Fatalf("read: %v", err)
	}
	return key
}

// progress decides the kept message once, with pass's readings.
func (u *senderUpdate) progress(t *testing.T, pass *messageProgressPass) (messageState, error) {
	t.Helper()
	record, err := u.host.messages.readRecord(u.run.ctx, u.key)
	if err != nil || record == nil {
		t.Fatalf("record: %v", err)
	}
	state, _, err := u.host.reconcileMessageStateIn(u.run.ctx, u.key, record, pass)
	return state, err
}

// swap places tag's build at the path as an installer does, before any
// registration of it.
func (u *senderUpdate) swap(t *testing.T, tag string) {
	t.Helper()
	if err := os.Rename(u.program, u.program+"."+tag+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, u.program, u.builds[tag])
}

// staged makes tags' builds the images OpenAbstractions staged for the path
// in its own accepted update.
func (u *senderUpdate) staged(tags ...string) {
	digests := map[string]bool{}
	for _, tag := range tags {
		digests[buildSHA(u.builds[tag])] = true
	}
	u.run.f.a.rights.policy.StagedImage = func(s rwire.Subject) string {
		if s != u.subject {
			return ""
		}
		raw, err := os.ReadFile(u.program)
		if err != nil || !digests[buildSHA(raw)] {
			return ""
		}
		return buildSHA(raw)
	}
}

func (u *senderUpdate) queued(t *testing.T, state messageState, err error, what string) {
	t.Helper()
	if err != nil || state.Held || state.Refused {
		t.Fatalf("%s: held=%v refused=%v err=%v; want the message queued", what, state.Held, state.Refused, err)
	}
}

// An accepted update of the sender whose file changed before its pin moved:
// the kept message stays queued for delivery and nobody is asked.
func TestQueuedMessageAfterSenderUpdateAsksNothing(t *testing.T) {
	u := newSenderUpdate(t)
	asked := u.questions()
	state, err := u.progress(t, nil)
	u.queued(t, state, err, "before the update")

	u.staged("n1", "other")
	u.swap(t, "n1")
	state, err = u.progress(t, nil)
	u.queued(t, state, err, "the file changed before the pin")
	if pin, _ := u.run.f.a.rights.policy.ProgramPinImage(u.run.ctx, u.subject); pin != buildSHA(u.builds["n"]) {
		t.Fatal("a kept message's decision moved the pin")
	}
	// A second update before any live call: the chain decides the same.
	u.swap(t, "other")
	state, err = u.progress(t, nil)
	u.queued(t, state, err, "a chain of two updates")
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("the update asked %d questions: %+v", n, u.run.f.a.book.List(true))
	}
	// The receiver reads its inbox after the update: the message once, and
	// a second read after it holds nothing.
	page := u.read(t, "")
	if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 || page.Messages[0].Body != "hello" {
		t.Fatalf("the first read after the update: %+v", page)
	}
	if again := u.read(t, page.Cursor); again.Outcome != msg.OutcomePage || len(again.Messages) != 0 {
		t.Fatalf("the second read: %+v", again)
	}
}

// read is the receiver's inbox read: each queued message decided with one
// fresh reading of the apps, then one page after the cursor.
func (u *senderUpdate) read(t *testing.T, after string) msg.Page {
	t.Helper()
	store := u.host.messages
	refs, err := store.queueCandidates(u.run.ctx, u.subject.Account, u.program, "destination")
	if err != nil {
		t.Fatal(err)
	}
	pass := newMessageProgressPass()
	permitted := map[string]string{}
	for _, ref := range refs {
		record, err := store.readRecord(u.run.ctx, ref.Key)
		if err != nil {
			t.Fatal(err)
		}
		if record == nil || record.Token != ref.Token {
			continue
		}
		_, allowed, err := u.host.reconcileForRead(u.run.ctx, ref.Key, record, pass)
		if err != nil {
			t.Fatalf("read decision: %v", err)
		}
		if allowed {
			permitted[ref.Key] = ref.Token
		}
	}
	page, _ := store.deliveryPage(u.run.ctx, u.subject.Account, u.program, "destination", "receiver", after, true, permitted, nil)
	return page
}

// The pin moved after the pass read the sender: the reading names the old
// image. The message waits without a question, the pin move wakes progress,
// and the next pass's fresh reading keeps it queued.
func TestQueuedMessageReadBeforeThePinMovedWaits(t *testing.T) {
	u := newSenderUpdate(t)
	asked := u.questions()
	pass := newMessageProgressPass()
	u.host.agentEnrollment(u.run.ctx, pass, fixturePanelApp, nil)

	u.staged("n1")
	u.swap(t, "n1")
	if ok, err := u.run.f.a.rights.policy.FollowProgramImage(u.run.ctx, u.subject, fixturePanelApp, u.fileKey(t), buildSHA(u.builds["n1"])); err != nil || !ok {
		t.Fatalf("the accepted update did not move the pin: %v %v", ok, err)
	}
	select {
	case s := <-u.moved:
		if s != u.subject {
			t.Fatalf("pin move named %+v", s)
		}
	case <-t.Context().Done():
		t.Fatal("the pin move woke nothing")
	}
	state, err := u.progress(t, pass)
	if !errors.Is(err, errMessageSenderWaits) || state.Held || state.Refused {
		t.Fatalf("a reading older than the pin: held=%v refused=%v err=%v; want it to wait", state.Held, state.Refused, err)
	}
	state, err = u.progress(t, newMessageProgressPass())
	u.queued(t, state, err, "the fresh reading after the pin moved")
	// A rollback the update accepts decides the same.
	u.staged("n")
	u.swap(t, "n")
	state, err = u.progress(t, nil)
	u.queued(t, state, err, "a rollback")
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("the update asked %d questions: %+v", n, u.run.f.a.book.List(true))
	}
}

// A program at the app's path that nothing accepted sends nothing and gets
// no question; the app's kept message waits.
func TestKeptMessageWaitsForAnUnacceptedProgram(t *testing.T) {
	u := newSenderUpdate(t)
	asked := u.questions()
	u.swap(t, "n1")
	state, err := u.progress(t, nil)
	u.queued(t, state, err, "an unaccepted program at the path")
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("an unaccepted program asked %d questions", n)
	}
}

// A Block after sending refuses the kept message; so does Turn off.
func TestKeptMessageRefusedAfterBlock(t *testing.T) {
	t.Run("block", func(t *testing.T) {
		u := newSenderUpdate(t)
		u.staged("n1")
		u.swap(t, "n1")
		if err := u.run.f.a.rights.policy.Set(u.subject, ActionApplicationMessage, "app:"+fixturePanelApp, false); err != nil {
			t.Fatal(err)
		}
		if state, err := u.progress(t, nil); err != nil || !state.Refused {
			t.Fatalf("after a Block: refused=%v err=%v", state.Refused, err)
		}
	})
	t.Run("turn off", func(t *testing.T) {
		u := newSenderUpdate(t)
		off := u.host.directory.removeForPerson(u.run.ctx, u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: u.revision(t)}, func() error { return nil })
		if off.Outcome != applications.OutcomeApplied {
			t.Fatalf("Turn off: %+v", off)
		}
		if state, err := u.progress(t, nil); err != nil || !state.Refused {
			t.Fatalf("after Turn off: refused=%v err=%v", state.Refused, err)
		}
	})
}

func (u *senderUpdate) fileKey(t *testing.T) string {
	t.Helper()
	f, err := os.Open(u.program)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	key, err := fileid.FileKeyOf(f)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// bodies is the message bodies of page.
func bodies(page msg.Page) []string {
	out := []string{}
	for _, m := range page.Messages {
		out = append(out, m.Body)
	}
	return out
}

// headerVisible is the headers read's verdict on key: listed or left out.
func (u *senderUpdate) headerVisible(t *testing.T, key string) bool {
	t.Helper()
	record, err := u.host.messages.readRecord(u.run.ctx, key)
	if err != nil || record == nil {
		t.Fatalf("record: %v", err)
	}
	o := &messageObserver{r: &messagesReceiver{host: u.host, ctx: u.run.ctx}, actor: messageActor{Account: u.subject.Account, Program: u.program, Application: fixturePanelApp, Context: "destination"}}
	visible, err := o.headerPermitted(key, record, false, newMessageProgressPass())
	if err != nil {
		t.Fatalf("headers read: %v", err)
	}
	return visible
}

// A message that waits for its sender's changed program to be accepted is
// left out of every read while the others are delivered, wakes nothing while
// it waits, and is delivered once when it is allowed.
func TestAWaitingMessageLeavesTheInboxOpen(t *testing.T) {
	u := newSenderUpdate(t)
	// The enrollment accepts the changed file; Rights does not accept it
	// against the pin until the update is staged.
	u.run.d.imageContinues = func(context.Context, rwire.Subject, string, string, string) (bool, error) { return true, nil }
	u.swap(t, "n1")
	other := filepath.Join(filepath.Dir(u.program), "helper.exe")
	otherSubject := rwire.Subject{Account: u.subject.Account, Program: other}
	if err := u.run.f.a.rights.policy.Set(otherSubject, ActionApplicationMessage, "app:"+fixturePanelApp, true); err != nil {
		t.Fatal(err)
	}
	waiting := u.key
	allowed := u.send(t, other, "allowed", "allowed")
	asked := u.questions()
	progress := &u.host.messages.progress
	progress.take()
	select {
	case <-progress.wake:
	default:
	}
	if state, err := u.progress(t, nil); !errors.Is(err, errMessageSenderWaits) || state.Held || state.Refused {
		t.Fatalf("the waiting message: held=%v refused=%v err=%v", state.Held, state.Refused, err)
	}
	// Waiting writes nothing that wakes a Wait or the progress worker.
	select {
	case <-progress.wake:
		t.Fatal("a waiting message woke progress")
	default:
	}
	if u.headerVisible(t, waiting) || !u.headerVisible(t, allowed) {
		t.Fatal("the headers read did not leave out exactly the waiting message")
	}
	page := u.read(t, "")
	if got := bodies(page); page.Outcome != msg.OutcomePage || len(got) != 1 || got[0] != "allowed" {
		t.Fatalf("the read beside a waiting message: %+v", page)
	}
	if again := u.read(t, page.Cursor); again.Outcome != msg.OutcomePage || len(again.Messages) != 0 {
		t.Fatalf("the confirmed read: %+v", again)
	}
	u.staged("n1")
	if !u.headerVisible(t, waiting) {
		t.Fatal("the allowed message is not listed")
	}
	page = u.read(t, "")
	if got := bodies(page); page.Outcome != msg.OutcomePage || len(got) != 1 || got[0] != "hello" {
		t.Fatalf("the read after the message was allowed: %+v", page)
	}
	if again := u.read(t, page.Cursor); again.Outcome != msg.OutcomePage || len(again.Messages) != 0 {
		t.Fatalf("the read after it: %+v", again)
	}
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("a waiting message asked %d questions", n)
	}
}

// A message that waits for its sender's image is tried again by the progress
// worker, further apart each time, and inbox reads in between neither reset
// the pause nor wake it. When the permission becomes valid with no notice to
// the runtime, the next try delivers it once.
func TestAWaitingMessageIsTriedAgainUntilItIsAllowed(t *testing.T) {
	u := newSenderUpdate(t)
	u.run.d.imageContinues = func(context.Context, rwire.Subject, string, string, string) (bool, error) { return true, nil }
	u.swap(t, "n1")
	record, err := u.host.messages.readRecord(u.run.ctx, u.key)
	if err != nil || record == nil {
		t.Fatal(err)
	}
	id := messageExpiryIdentity{u.key, record.Token}
	ref := messagePointer{Key: u.key, Token: record.Token, ExpiresUnixMs: record.ExpiresUnixMs}
	due := messageProgressDeadlines{answer: map[messageExpiryIdentity]int64{}, forward: map[messageExpiryIdentity]int64{}, retry: map[messageExpiryIdentity]messageProgressRetry{},
		verify: map[messageExpiryIdentity]messageProgressRetry{}, forwardRetry: map[messageExpiryIdentity]int{}, waitingStart: map[messageExpiryIdentity]string{}}
	progress := &u.host.messages.progress
	progress.take()
	// try is one due retry of the worker: it carries the attempt it was
	// scheduled with.
	try := func() error {
		retrying := map[messageExpiryIdentity]int{}
		if retry, ok := due.retry[id]; ok {
			retrying[id] = retry.attempt
			delete(due.retry, id)
		}
		return u.host.reconcileMessageChanges(u.run.ctx, []messagePointer{ref}, &due, retrying)
	}
	var last messageProgressRetry
	for attempt := 1; attempt <= 3; attempt++ {
		if err := try(); !errors.Is(err, errMessageSenderWaits) {
			t.Fatalf("try %d: %v; want it to wait", attempt, err)
		}
		retry, ok := due.retry[id]
		if !ok || retry.attempt != attempt || retry.at-u.host.messages.now().UnixMilli() <= last.at-u.host.messages.now().UnixMilli() && attempt > 1 {
			t.Fatalf("try %d scheduled %+v after %+v; want a longer pause each time", attempt, retry, last)
		}
		last = retry
		if page := u.read(t, ""); len(page.Messages) != 0 {
			t.Fatalf("a read handed out the waiting message: %+v", page)
		}
		records, _, _, all, _ := progress.take()
		if _, woke := records[id]; woke || all {
			t.Fatal("a read woke the waiting message's progress")
		}
	}
	// The permission becomes valid with no notice to the runtime.
	u.staged("n1")
	if err := try(); err != nil {
		t.Fatalf("the retry after the permission became valid: %v", err)
	}
	if _, ok := due.retry[id]; ok {
		t.Fatal("a delivered message is still tried again")
	}
	page := u.read(t, "")
	if got := bodies(page); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("the read after the retry: %+v", page)
	}
	if again := u.read(t, page.Cursor); len(again.Messages) != 0 {
		t.Fatalf("the read after it: %+v", again)
	}
}
