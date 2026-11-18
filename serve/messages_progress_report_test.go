package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A slice of live records between enrolled agents completed within the
// background budget only when each record read both agents' enrollment and
// image once; at the measured 7-25 ms per Windows image verification the
// installed preview failed every pass with "expiry cleanup unavailable".
func TestMessageProgressSteadyLiveSliceFitsBudget(t *testing.T) {
	h, _, _, _, _ := messagesStartProgressFixture(t)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	actor := messageActor{Account: h.messageRights.owner, Program: program, Application: "sender", Context: "source"}
	receiver := h.directory.descriptors["receiver"].Program
	clock := time.Now()
	h.messages.now = func() time.Time { return clock }
	// The per-pair hourly bound admits 20 sends; the receiver queue holds 50.
	for i := range 48 {
		if i%15 == 14 {
			clock = clock.Add(time.Hour)
		}
		request := msg.SendRequest{To: "app:receiver", Context: "ctx", Kind: msg.KindNote, Subject: fmt.Sprintf("note %d", i), Body: fmt.Sprintf("body %d", i), IdempotencyKey: fmt.Sprintf("note-%d", i), ExpiresUnixMs: clock.Add(7 * 24 * time.Hour).UnixMilli()}
		if got := h.messages.accept(t.Context(), actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(i, got)
		}
	}
	read := h.directory.agentImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var images atomic.Int32
	h.directory.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		images.Add(1)
		select {
		case <-time.After(40 * time.Millisecond):
		case <-ctx.Done():
			return applicationAgentImage{}, ctx.Err()
		}
		return read(ctx, program, binding)
	}
	var reports []error
	h.ctx, h.report = t.Context(), func(err error) { reports = append(reports, err) }
	for pass := range 3 {
		images.Store(0)
		if failing := h.messageProgressTick(""); failing != "" || len(reports) != 0 {
			t.Fatal("steady pass failed", pass, failing, reports)
		}
		// One verification per enrolled agent, sender and receiver.
		if n := images.Load(); n > 2 {
			t.Fatal("pass verified an agent image per record", pass, n)
		}
	}
}

// messagesProgressSends accepts n messages of kind from the fixture's sender
// to its receiver, advancing the store clock past the per-pair hourly bound.
func messagesProgressSends(t *testing.T, h *applicationsHost, kind msg.Kind, n int) *time.Time {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	actor := messageActor{Account: h.messageRights.owner, Program: program, Application: "sender", Context: "source"}
	receiver := h.directory.descriptors["receiver"].Program
	clock := time.Now()
	h.messages.now = func() time.Time { return clock }
	for i := range n {
		if i%15 == 14 {
			clock = clock.Add(time.Hour)
		}
		request := msg.SendRequest{To: "app:receiver", Context: "ctx", Kind: kind, Subject: fmt.Sprintf("subject %d", i), Body: fmt.Sprintf("body %d", i), IdempotencyKey: fmt.Sprintf("send-%d", i), ExpiresUnixMs: clock.Add(7 * 24 * time.Hour).UnixMilli()}
		if kind == msg.KindQuestion {
			request.AnswerByUnixMs = clock.Add(24 * time.Hour).UnixMilli()
		}
		if got := h.messages.accept(t.Context(), actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(i, got)
		}
	}
	return &clock
}

// Wake is on for questions and the receiver runs. The start check reads
// presence before its fresh consent read, so pending questions to a running
// receiver add no image verification to the pass.
func TestMessageProgressWakeRunningReceiverReadsAgentsOnce(t *testing.T) {
	h, _, _, calls, _ := messagesStartProgressFixture(t)
	messagesProgressSends(t, h, msg.KindQuestion, 40)
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return defaultMessageStartSettings(), nil
	}
	h.directory.instances["running"] = applicationLease{application: "receiver", owner: rights.Subject{Account: h.messageRights.owner, Program: h.directory.descriptors["receiver"].Program}, session: "fixture", deadline: time.Now().Add(time.Hour)}
	read := h.directory.agentImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var images atomic.Int32
	h.directory.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		images.Add(1)
		return read(ctx, program, binding)
	}
	var reports []error
	h.ctx, h.report = t.Context(), func(err error) { reports = append(reports, err) }
	for pass := range 3 {
		images.Store(0)
		if failing := h.messageProgressTick(""); failing != "" || len(reports) != 0 {
			t.Fatal("wake pass failed", pass, failing, reports)
		}
		if n := images.Load(); n > 2 {
			t.Fatal("start check verified agent images per question", pass, n)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("running receiver started", calls.Load())
	}
}

// One broken exact record must leave the later records actionable even
// before its own one-shot retry. Repairing it must not sweep the others.
func TestMessageProgressSubscriberReachesLaterRecordsAfterOneFault(t *testing.T) {
	h, key, _, _, _ := messagesStartProgressFixture(t)
	messagesProgressSends(t, h, msg.KindNote, 4)
	h.messages.now = time.Now
	path := h.messages.recordPath(key)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, messageRecordLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	h.messages.progress.take()
	h.messages.progress.publish(true, false)
	reported := make(chan error, 4)
	h.report = func(err error) { reported <- err }
	passes := startMessagesSubscriberFixture(t, h, false)
	if count := waitMessagesSubscriberPass(t, passes); count != 5 {
		t.Fatal("the first record failure stopped later work", count)
	}
	select {
	case err := <-reported:
		if !strings.Contains(err.Error(), "record exceeds read limit") {
			t.Fatal("unexpected failed receipt", err)
		}
	case <-testWait(t):
		t.Fatal("broken exact receipt did not report")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if count := waitMessagesSubscriberPass(t, passes); count != 1 {
		t.Fatal("the exact recovery swept later records", count)
	}
	expectMessagesSubscriberIdle(t, passes)
}

func TestMessageProgressReportsFailureOnceAndRecovery(t *testing.T) {
	s, now, _, _ := messagesStoreFixture(t)
	var reports []string
	h := &applicationsHost{messages: s, ctx: t.Context(), report: func(err error) { reports = append(reports, err.Error()) }}
	head := filepath.Join(s.dir, "expiry", "head.json")
	if err := os.WriteFile(head, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	failing := ""
	for range 3 {
		failing = h.messageExpiryTick(failing)
		*now = now.Add(messageExpiryRetry)
	}
	want := "messages: expiry cleanup unavailable: messages: invalid expiry head"
	if len(reports) != 1 || reports[0] != want || failing == "" {
		t.Fatal("repeated failure", reports, failing)
	}
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		failing = h.messageExpiryTick(failing)
	}
	if len(reports) != 2 || reports[1] != "messages: expiry cleanup recovered" || failing != "" {
		t.Fatal("recovery", reports, failing)
	}
	// Nothing to do is success and stays quiet.
	if failing = h.messageExpiryTick(failing); failing != "" || len(reports) != 2 {
		t.Fatal("idle pass reported", reports, failing)
	}
}

func TestMessageProgressFailureClassOmitsDetail(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.Join(errors.New("messages: current agent metadata unavailable"), context.DeadlineExceeded), "pass budget exceeded"},
		{fmt.Errorf("messages: read: %w", &fs.PathError{Op: "open", Path: `C:\Users\person\private\state.json`, Err: fs.ErrPermission}), "file open: permission denied"},
		{fmt.Errorf("messages: move: %w", &os.LinkError{Op: "rename", Old: `C:\Users\person\a`, New: `C:\Users\person\b`, Err: fs.ErrExist}), "file rename: file already exists"},
		{os.NewSyscallError("FlushFileBuffers", errors.New("handle closed")), "system call FlushFileBuffers: handle closed"},
		{errors.New("messages: invalid expiry cursor"), "messages: invalid expiry cursor"},
		// 159 ASCII bytes and a two-byte rune straddle the 160-byte cut.
		{errors.New(strings.Repeat("a", 159) + "\u00e9tail"), strings.Repeat("a", 159)},
	} {
		if got := messageProgressFailureClass(c.err); got != c.want || strings.Contains(got, "person") || !utf8.ValidString(got) {
			t.Fatal(c.err, got)
		}
	}
}
