package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func startMessagesSubscriberFixture(t *testing.T, h *applicationsHost, recover bool) <-chan int {
	t.Helper()
	ctx, cancel := testWaitContext(t, h.ctx)
	h.ctx = ctx
	passes := make(chan int, 128)
	h.messages.inspect = func(op string, n int) {
		if op == "progress_pass_done" {
			passes <- n
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.runMessageChanges()
	}()
	expired := make(chan struct{})
	if recover {
		go func() {
			defer close(expired)
			h.runMessageExpiry()
		}()
	} else {
		close(expired)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-testWait(t):
			t.Error("messages subscriber did not stop")
		}
		select {
		case <-expired:
		case <-testWait(t):
			t.Error("messages expiry did not stop")
		}
		h.messageStarts.wait()
	})
	return passes
}

func waitMessagesSubscriberPass(t *testing.T, p <-chan int) int {
	t.Helper()
	select {
	case count := <-p:
		return count
	case <-testWait(t):
		t.Fatal("message progress did not complete")
		return 0
	}
}

func expectMessagesSubscriberIdle(t *testing.T, p <-chan int) {
	t.Helper()
	// Observe one full former one-second tick plus a 100 ms dispatch margin.
	const idleObservation = 1100 * time.Millisecond
	idle := time.NewTimer(idleObservation)
	defer idle.Stop()
	select {
	case count := <-p:
		t.Fatal("idle message progress ran", count)
	case <-idle.C:
	}
}

type subscriberAuditSink struct {
	fail int
	seen atomic.Int32
}

func (s *subscriberAuditSink) Write(logstore.Record) error {
	if s.fail > 0 {
		s.fail--
		return errors.New("fixture audit unavailable")
	}
	s.seen.Add(1)
	return nil
}

func TestMessagesSubscriberRetriesExactPendingAudit(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	h := &applicationsHost{messages: s, ctx: ctx}
	sink := &subscriberAuditSink{fail: 1}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.messageAudit.close)
	if got := s.accept(ctx, actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	// The receipt is already elapsed when the live subscriber sees it.
	// Keep expiry inactive here to prove the exact failure's retry is the
	// sole follow-up, independent of any later canonical write.
	leaseEnd, elapsedFrom := time.UnixMilli(request.ExpiresUnixMs), time.Now()
	s.now = func() time.Time { return leaseEnd.Add(time.Since(elapsedFrom)) }
	passes := startMessagesSubscriberFixture(t, h, false)
	if count := waitMessagesSubscriberPass(t, passes); count != 1 || sink.seen.Load() != 0 {
		t.Fatal("first pass did not leave exactly one failed audit", count, sink.seen.Load())
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("audit retry was not exact", count)
	}
	row, err := s.readRecord(ctx, s.key(actor, request.IdempotencyKey))
	if err != nil || row == nil || !row.AuditDone || sink.seen.Load() != 1 {
		t.Fatal(row, err, sink.seen.Load())
	}
	expectMessagesSubscriberIdle(t, passes)
}

func TestMessagesSubscriberWakesOnlyAfterVerifyingAmbiguousAcceptance(t *testing.T) {
	for _, mode := range []string{"visible", "wrong queue token", "missing ID locator"} {
		t.Run(mode, func(t *testing.T) {
			s, _, actor, request := messagesStoreFixture(t)
			ctx := t.Context()
			receiver := "native-claude"
			before := s.changes.Load()
			s.boundary = func(point string) error {
				if point == "record_published" {
					return errors.New("stop after canonical commit, before publishing queue and pair indexes")
				}
				return nil
			}
			if sent := s.accept(ctx, actor, receiver, request, false, ""); sent.Outcome != msg.OutcomeUnknown {
				t.Fatal(sent)
			}
			if s.changes.Load() != before {
				t.Fatal("the ambiguous writer woke readers before verification")
			}
			key := s.key(actor, request.IdempotencyKey)
			record, err := s.readRecord(ctx, key)
			if err != nil || record == nil {
				t.Fatal("canonical acceptance missing", err)
			}
			queuePath := s.queuePath(actor.Account, receiver, request.Context)
			raw, err := cas.ReadLimitContext(ctx, queuePath, 64<<10)
			if err != nil {
				t.Fatal(err)
			}
			queue, err := readMessageQueue(raw)
			if err != nil || len(queue.Pointers) != 1 || !queue.Pointers[0].Pending || queue.Pointers[0].Token != record.Token {
				t.Fatal("fixture did not leave the original pending reservation", queue.Pointers, err)
			}
			switch mode {
			case "wrong queue token":
				other, err := applicationToken()
				if err != nil || other == record.Token {
					t.Fatal("fixture alternative token unavailable", err)
				}
				err = cas.ChangeLimitContext(ctx, queuePath, 64<<10, func([]byte) ([]byte, error) {
					queue.Pointers[0].Token = other
					return json.Marshal(queue)
				})
				if err != nil {
					t.Fatal(err)
				}
			case "missing ID locator":
				path := filepath.Join(s.dir, "ids", messageDigest(record.ID)+".json")
				if err := cas.ChangeLimitContext(ctx, path, 4096, func([]byte) ([]byte, error) {
					return nil, cas.Delete
				}); err != nil {
					t.Fatal(err)
				}
			}

			_, _, uncertain, _, _ := s.progress.take()
			id := messageExpiryIdentity{key, record.Token}
			if _, found := uncertain[id]; !found || len(uncertain) != 1 {
				t.Fatal("writer did not enqueue its exact occurrence for verification")
			}
			worker := messageProgressDeadlines{verify: map[messageExpiryIdentity]messageProgressRetry{id: {}}}
			host := &applicationsHost{messages: s, ctx: ctx}
			pending := map[messageExpiryIdentity]int{}
			worker.verifyAcceptances(host, pending)
			if _, found := pending[id]; !found {
				t.Fatal("verification lost the existing canonical progress edge")
			}
			want := before
			if mode == "visible" {
				want++
			}
			worker.verifyAcceptances(host, pending)
			if got := s.changes.Load(); got != want {
				t.Fatalf("mailbox generation %d, want %d", got, want)
			}
			if mode == "visible" {
				refs, err := s.queueCandidates(ctx, actor.Account, receiver, request.Context)
				if err != nil || len(refs) != 1 || refs[0].Token != record.Token {
					t.Fatal("proved acceptance was not visible to body readers", refs, err)
				}
				s.boundary = nil
				replay := s.accept(ctx, actor, receiver, request, false, "")
				if replay.Outcome != msg.OutcomeSent || replay.MessageID != record.ID {
					t.Fatal("verification changed exact-key receipt recovery", replay)
				}
			}
		})
	}
}

func TestMessagesSubscriberRecoversRetainedRecordsAtStartup(t *testing.T) {
	h, key, retained, _, _ := messagesStartProgressFixture(t)
	reopened, err := openMessageStore(filepath.Dir(h.messages.dir), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	h.messages = reopened
	passes := startMessagesSubscriberFixture(t, h, true)
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("startup did not submit the exact retained receipt", count)
	}
	row, err := reopened.readRecord(h.ctx, key)
	if err != nil || row == nil || row.Token != retained.Token {
		t.Fatal(row, err)
	}
	expectMessagesSubscriberIdle(t, passes)
}

func TestMessagesSubscriberOneDurableDeliveryOnePass(t *testing.T) {
	h, _, seed, _, _ := messagesStartProgressFixture(t)
	request := msg.SendRequest{To: "app:receiver", Context: "ctx", Kind: msg.KindNote, Subject: "delivery", Body: "delivery",
		IdempotencyKey: "delivery", ExpiresUnixMs: seed.ExpiresUnixMs}
	s := h.messages
	if got := s.accept(h.ctx, seed.Actor, seed.Receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(seed.Actor, request.IdempotencyKey)
	row, err := s.readRecord(h.ctx, key)
	if err != nil || row == nil || row.Delivery != nil {
		t.Fatal("note did not begin queued", row, err)
	}
	passes := startMessagesSubscriberFixture(t, h, false)
	if count := waitMessagesSubscriberPass(t, passes); count != 2 {
		t.Fatal("startup acceptance batch", count)
	}
	expectMessagesSubscriberIdle(t, passes)
	if err := s.acknowledge(h.ctx, messagePointer{Key: key, Token: row.Token, ExpiresUnixMs: row.ExpiresUnixMs}); err != nil {
		t.Fatal(err)
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("a single delivery swept unrelated records", count)
	}
	row, err = s.readRecord(h.ctx, key)
	if err != nil || row == nil || row.Delivery == nil || row.Delivery.State != msg.DeliveryDelivered {
		t.Fatal("durable delivery", row, err)
	}
	expectMessagesSubscriberIdle(t, passes)
}

func TestMessagesSubscriberHeldCodexStartRechecksOnHelperAnnouncement(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixtureWith(t, "", "codex-v1", &msg.ChatBinding{ChatID: codexChatThread})
	var running atomic.Bool
	running.Store(true)
	h.directory.messageCodexRunning = func(context.Context) (bool, error) { return running.Load(), nil }
	allowMessageStartFixture(t, h, key, r)
	queued, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	program := h.directory.descriptors["receiver"].Program
	receiver := rights.Subject{Account: h.messageRights.owner, Program: program}
	if err := h.messageRights.policy.RegisterAction(ActionApplicationAnnounce); err != nil {
		t.Fatal(err)
	}
	if err := h.messageRights.policy.Set(receiver, ActionApplicationAnnounce, "app:receiver", true); err != nil {
		t.Fatal(err)
	}
	running.Store(false)
	h.stopMessageRecheck = h.followMessageChanges(h.ctx)
	t.Cleanup(h.stopMessageRecheck)
	admitted := make(chan applicationMessageStartRequest, 1)
	h.directory.launchMessageStart = func(_ context.Context, request applicationMessageStartRequest, _ func(context.Context) error) error {
		calls.Add(1)
		admitted <- request
		return nil
	}
	passes := startMessagesSubscriberFixture(t, h, false)
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("initial accepted turn was not exact", count)
	}
	if calls.Load() != 0 {
		t.Fatal("a closed Codex app started")
	}
	expectMessagesSubscriberIdle(t, passes)
	running.Store(true)
	// Use the original presence registration and Rights checks. The new
	// helper announces a different chat; it does not own the retained target.
	got := h.directory.announce(h.ctx, receiver, wire.ApplicationPresence{
		Application: "receiver", LeaseMs: 60000,
		Contexts: []wire.ApplicationContext{{Name: "another-chat"}},
	})
	if got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("helper announcement refused", got)
	}
	select {
	case start := <-admitted:
		if start.Message != key+":"+r.Token || start.Target != queued.Context || start.Cold == nil || start.Cold.Context != queued.Context {
			t.Fatal("another turn started", start.Message, start.Target)
		}
	case <-testWait(t):
		t.Fatal("authenticated helper appearance did not reach the held start")
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 || calls.Load() != 1 {
		t.Fatal("helper appearance swept unrelated records or launched twice", count, calls.Load())
	}
}

func TestMessagesSubscriberLeaseDeadlineReachesHeldStart(t *testing.T) {
	h, _, _, _, _ := messagesStartProgressFixture(t)
	asked := make(chan struct{}, 1)
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, _ string) string {
		if action == grants.ApplicationMessageStartAction {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		return "pending-native-person-question"
	}
	receiver := rights.Subject{Account: h.messageRights.owner, Program: h.directory.descriptors["receiver"].Program}
	// The shortest native lease is one second. Allow another second for
	// the initial reconciliation to install its absolute deadline.
	const initialLease = 2 * time.Second
	leaseEnd := h.directory.now().Add(initialLease)
	h.directory.instances["running"] = applicationLease{application: "receiver", owner: receiver, session: "fixture", deadline: leaseEnd}
	t.Cleanup(h.followMessageChanges(h.ctx))
	passes := startMessagesSubscriberFixture(t, h, false)
	waitMessagesSubscriberPass(t, passes)
	select {
	case <-asked:
		if h.directory.now().Before(leaseEnd) {
			t.Fatal("startup consent requested before the lease ended")
		}
	case <-testWait(t):
		t.Fatal("absolute presence lease did not wake the exact held start")
	}
}

func TestMessagesSubscriberRetriesOneTypedConfigChange(t *testing.T) {
	h, _, _, _, _ := messagesStartProgressFixture(t)
	options := runtimeFlags{stateDir: t.TempDir()}
	_, path := isolatedConfigStore(options.stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"messages_start_questions":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	serveRuntimeConfigFixture(t, &options, path)
	configureRuntimeMessageStartSettings(h, options)
	read := h.messageStartSettings
	var interrupted atomic.Bool
	h.messageStartSettings = func(ctx context.Context, application string) (messageStartSettings, error) {
		if interrupted.CompareAndSwap(true, false) {
			return messageStartSettings{}, errors.New("fixture transient typed settings read failure")
		}
		return read(ctx, application)
	}
	nativeSource := h.messageStartConfig
	h.messageStartConfig = func(ctx context.Context) (messageStartConfigSubscription, error) {
		subscription, err := nativeSource(ctx)
		if err != nil {
			return messageStartConfigSubscription{}, err
		}
		single := make(chan struct{}, 1)
		go func() {
			defer close(single)
			select {
			case <-ctx.Done():
			case _, ok := <-subscription.changes:
				if ok {
					single <- struct{}{}
				}
				<-ctx.Done()
			}
		}()
		return messageStartConfigSubscription{changes: single, cause: subscription.cause, stop: subscription.stop}, nil
	}
	asked := make(chan struct{}, 1)
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, _ string) string {
		if action == grants.ApplicationMessageStartAction {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		return "pending-native-person-question"
	}
	passes := startMessagesSubscriberFixture(t, h, false)
	waitMessagesSubscriberPass(t, passes)
	select {
	case <-asked:
		t.Fatal("disabled typed settings reached startup consent")
	default:
	}
	interrupted.Store(true)
	if err := os.WriteFile(path, []byte(`{"messages_start_questions":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
		if interrupted.Load() {
			t.Fatal("fixture did not interrupt the only observer notification")
		}
	case <-testWait(t):
		t.Fatal("the sole typed Config change was lost on a transient read")
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("settings retry swept unrelated rows", count)
	}
	expectMessagesSubscriberIdle(t, passes)
}

func TestMessagesSubscriberRetriesLateLaunchValidation(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	allowMessageStartFixture(t, h, key, r)
	profile := h.directory.messageStartProfile
	var interrupted atomic.Bool
	h.directory.messageStartProfile = func(ctx context.Context, desc wire.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		target, err := profile(ctx, desc)
		if err == nil {
			check := target.Validate
			target.Validate = func(work context.Context) error {
				if !interrupted.Swap(true) {
					return errors.New("fixture transient native proof read failure")
				}
				return check(work)
			}
		}
		return target, err
	}
	launched := make(chan applicationMessageStartRequest, 1)
	h.directory.launchMessageStart = func(_ context.Context, request applicationMessageStartRequest, _ func(context.Context) error) error {
		calls.Add(1)
		launched <- request
		return nil
	}
	passes := startMessagesSubscriberFixture(t, h, false)
	if count := waitMessagesSubscriberPass(t, passes); count != 1 || calls.Load() != 0 || !interrupted.Load() {
		t.Fatal("first pass failed to defer exact native proof", count, calls.Load())
	}
	select {
	case request := <-launched:
		if request.Message != key+":"+r.Token || calls.Load() != 1 {
			t.Fatal("retry launched another occurrence", request.Message)
		}
	case <-testWait(t):
		t.Fatal("transient native validation did not recover")
	}
}

func TestMessagesSubscriberReconnectsTypedConfigAfterSourceClosed(t *testing.T) {
	h, _, question, _, _ := messagesStartProgressFixture(t)
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	h.messages.now = func() time.Time { return time.Unix(0, now.Load()) }
	receiver := rights.Subject{Account: h.messageRights.owner, Program: h.directory.descriptors["receiver"].Program}
	h.directory.instances["running"] = applicationLease{application: "receiver", owner: receiver, session: "fixture", deadline: time.UnixMilli(question.ExpiresUnixMs)}
	t.Cleanup(h.followMessageChanges(h.ctx))
	options := runtimeFlags{stateDir: t.TempDir()}
	_, path := isolatedConfigStore(options.stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"messages_start_questions":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	serveRuntimeConfigFixture(t, &options, path)
	configureRuntimeMessageStartSettings(h, options)
	nativeSource := h.messageStartConfig
	disconnected := make(chan struct{})
	var subscriptions atomic.Int32
	h.messageStartConfig = func(ctx context.Context) (messageStartConfigSubscription, error) {
		if subscriptions.Add(1) == 1 {
			return messageStartConfigSubscription{
				changes: disconnected,
				cause:   func() error { return errors.New("fixture Config directory moved") },
				stop:    func() {},
			}, nil
		}
		return nativeSource(ctx)
	}
	report := make(chan error, 4)
	h.report = func(err error) { report <- err }
	asked := make(chan struct{}, 1)
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, _ string) string {
		if action == grants.ApplicationMessageStartAction {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		return "pending-native-person-question"
	}
	passes := startMessagesSubscriberFixture(t, h, false)
	waitMessagesSubscriberPass(t, passes)
	select {
	case <-asked:
		t.Fatal("an existing receiver reached startup consent")
	default:
	}
	if err := os.WriteFile(path, []byte(`{"messages_start_questions":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	close(disconnected)
	select {
	case err := <-report:
		if !strings.Contains(err.Error(), "fixture Config directory moved") {
			t.Fatal("lost the Config owner failure cause", err)
		}
	case <-testWait(t):
		t.Fatal("Config observation failure did not report")
	}
	// The message becomes a held start while the source is disconnected
	// and settings are temporarily disabled. The replacement will report
	// the same enabled value the subscriber cached before disconnect.
	if !h.directory.lock(h.ctx) {
		t.Fatal("directory lock", h.ctx.Err())
	}
	lease := h.directory.instances["running"]
	lease.deadline = h.directory.now()
	h.directory.instances["running"] = lease
	h.directory.expireLocked()
	h.directory.unlock()
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("receiver lapse was not exact", count)
	}
	select {
	case <-asked:
		t.Fatal("disabled settings admitted a start while the watcher was down")
	default:
	}
	if err := os.WriteFile(path, []byte(`{"messages_start_questions":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	now.Add(messageExpiryRetry.Nanoseconds())
	select {
	case <-asked:
		if subscriptions.Load() != 2 {
			t.Fatal("startup occurred before the Config owner reconnected", subscriptions.Load())
		}
	case <-testWait(t):
		t.Fatal("typed settings changed during the observer gap were lost")
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("reconnect swept unrelated rows", count)
	}
	expectMessagesSubscriberIdle(t, passes)
}
