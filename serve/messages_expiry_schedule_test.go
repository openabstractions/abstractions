package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessagesExpiryOrdersDurableBackfillAfterRestart(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	const receiver = "native-claude"
	for _, name := range []string{"last", "first", "second"} {
		request.IdempotencyKey, request.Subject = name, name
		switch name {
		case "first":
			request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
		case "second":
			request.ExpiresUnixMs = now.Add(2 * time.Hour).UnixMilli()
		default:
			request.ExpiresUnixMs = now.Add(3 * time.Hour).UnixMilli()
		}
		if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(name, got)
		}
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(4 * time.Hour)
	for i, name := range []string{"first", "second", "last"} {
		pass, cancel := context.WithCancel(ctx)
		visits := 0
		reopened.inspect = func(kind string, n int) {
			if kind == "expire_record" {
				visits += n
				if visits > 1 {
					cancel()
				}
			}
		}
		err := reopened.expiryStep(pass)
		cancel()
		if i < 2 && !errors.Is(err, context.Canceled) || i == 2 && err != nil {
			t.Fatal("unexpected pass result", name, err)
		}
		read, err := reopened.readRecord(ctx, s.key(actor, name))
		if err != nil || read == nil || read.Profile != "messages-expired@1" || len(read.Spec) != 0 {
			t.Fatal("expected next due record to expire", name, read, err)
		}
		if i < 2 {
			last, err := reopened.readRecord(ctx, s.key(actor, "last"))
			if err != nil || last == nil || last.Profile != "messages-record@1" || len(last.Spec) == 0 {
				t.Fatal("later durable record expired out of order", last, err)
			}
		}
	}
}

func TestMessagesExpiryWakesForEarlierPublicationAndStops(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	s.now = time.Now
	// The quiet timer is much later than this test's whole wait. Give the
	// earlier acceptance one second beyond the normal two-second pass and
	// allow four more pass budgets for scheduling and observation.
	const (
		futureLifetime  = time.Hour
		earlierLifetime = 3 * time.Second
		testBudget      = 15 * time.Second
	)
	request.ExpiresUnixMs = time.Now().Add(futureLifetime).UnixMilli()
	request.IdempotencyKey = "future"
	const receiver = "native-claude"
	if got := s.accept(t.Context(), actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testBudget)
	done := make(chan struct{})
	h := &applicationsHost{messages: s, ctx: ctx}
	go func() { defer close(done); h.runMessageExpiry() }()
	t.Cleanup(func() { cancel(); <-done })
	await := func(ready func() bool) {
		t.Helper()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for !ready() {
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatal("expiry worker did not reach expected state", ctx.Err())
			}
		}
	}
	await(func() bool {
		at, ok := s.nextExpiry()
		return ok && at.UnixMilli() == request.ExpiresUnixMs
	})
	// Give the native acceptance and page publication time to finish. The
	// worker was previously waiting for a deadline an hour away.
	request.IdempotencyKey, request.Subject = "earlier", "earlier"
	request.ExpiresUnixMs = time.Now().Add(earlierLifetime).UnixMilli()
	if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	await(func() bool {
		row, err := s.readRecord(ctx, s.key(actor, "earlier"))
		return err == nil && row != nil && row.Profile == "messages-expired@1"
	})
	if future, err := s.readRecord(ctx, s.key(actor, "future")); err != nil || future == nil || len(future.Spec) == 0 {
		t.Fatal("expiry changed the future record", future, err)
	}
	cancel()
	<-done
}

func TestMessagesExpiryKeepsAnAuditPendingWithoutBusyRetry(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	sink := &messageAuditSink{}
	h := &applicationsHost{messages: s}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	if got := s.accept(ctx, actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	*now = now.Add(2 * time.Hour)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	key := s.key(actor, request.IdempotencyKey)
	row, err := s.readRecord(ctx, key)
	if err != nil || row == nil || row.Profile != "messages-expired@1" || len(row.Spec) != 0 || row.Audit == nil || row.AuditDone {
		t.Fatal("expiry lost the pending metadata or retained body", row, err)
	}
	if next, ok := s.nextExpiry(); !ok || !next.Equal(now.Add(messageExpiryRetry)) {
		t.Fatal("unsettled expiry did not wait for a later attempt", next, ok)
	}
	s.inspect = func(kind string, _ int) {
		if kind == "expire_record" || kind == "expiry_page_read" {
			t.Fatal("unsettled expiry retried before its next deadline", kind)
		}
	}
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	s.inspect = nil
	if err := h.flushMessageAudit(ctx, key, row.Token); err != nil || len(sink.records) != 1 {
		t.Fatal("live audit owner did not finish the expiry effect", err, sink.records)
	}
	*now = now.Add(messageExpiryRetry)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	if refs := s.expiry.progressRefs(); len(refs) != 0 {
		t.Fatal("settled acceptance stayed on the live roster", refs)
	}
	if _, ok := s.nextExpiry(); ok {
		t.Fatal("settled expiry kept a periodic wake")
	}
}

func TestMessagesExpiryKeepsExactEntryWhenRecordUnreadable(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	if got := s.accept(ctx, actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	row, err := s.readRecord(ctx, key)
	if err != nil || row == nil {
		t.Fatal(row, err)
	}
	headRaw, err := os.ReadFile(s.expiryHeadPath())
	if err != nil {
		t.Fatal(err)
	}
	head, err := readMessageExpiryHead(headRaw)
	if err != nil || head.First == "" {
		t.Fatal(head, err)
	}
	pagePath := s.expiryPagePath(head.First)
	pageRaw, err := os.ReadFile(pagePath)
	if err != nil {
		t.Fatal(err)
	}
	// Neither the canonical record nor its recovery evidence can be read.
	paths := []string{s.recordPath(key), s.statePath(key, row.Token)}
	before := make([][]byte, len(paths))
	for i, path := range paths {
		before[i], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(2 * time.Hour)
	if err := s.expiryStep(ctx); err == nil {
		t.Fatal("an unreadable expiry reported success")
	}
	if actual, err := os.ReadFile(pagePath); err != nil || !bytes.Equal(pageRaw, actual) {
		t.Fatal("unreadable record changed the exact expiry pointer", err)
	}
	for i, path := range paths {
		if err := os.WriteFile(path, before[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(messageExpiryRetry)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	settled, err := s.readRecord(ctx, key)
	if err != nil || settled == nil || settled.Token != row.Token || settled.Profile != "messages-expired@1" || len(settled.Spec) != 0 {
		t.Fatal("restored acceptance did not expire under its exact token", settled, err)
	}
}

func TestMessagesExpiryProcessesVerifiedPrefixWhileTailIsMissing(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	const receiver = "native-claude"
	first := s.accept(ctx, actor, receiver, request, true, "")
	if first.Outcome != msg.OutcomeSent {
		t.Fatal(first)
	}
	firstKey := s.key(actor, request.IdempotencyKey)
	for i := range messageExpiryPageEntries {
		request.IdempotencyKey = "tail-alias-" + strconv.Itoa(i)
		got := s.accept(ctx, actor, receiver, request, false, "")
		if got.Outcome != msg.OutcomeSent || got.MessageID != first.MessageID {
			t.Fatal(i, got)
		}
	}
	headRaw, err := os.ReadFile(s.expiryHeadPath())
	if err != nil {
		t.Fatal(err)
	}
	head, err := readMessageExpiryHead(headRaw)
	if err != nil || head.First == "" || head.Last == head.First {
		t.Fatal(head, err)
	}
	tailPath := s.expiryPagePath(head.Last)
	tail, err := os.ReadFile(tailPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(tailPath); err != nil {
		t.Fatal(err)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Hour)
	for range 2 {
		if err := reopened.expiryStep(ctx); err != nil {
			t.Fatal("read verified first page", err)
		}
	}
	for range 2 {
		if err := reopened.expiryStep(ctx); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("missing tail stopped reporting unavailable", err)
		}
	}
	if first, err := reopened.readRecord(ctx, firstKey); err != nil || first == nil || first.Profile != "messages-expired@1" {
		t.Fatal("the missing tail stopped verified earlier work", first, err)
	}
	if unchanged, err := os.ReadFile(s.expiryHeadPath()); err != nil || !bytes.Equal(unchanged, headRaw) {
		t.Fatal("pruning advanced a chain with a missing page", err)
	}
	if err := os.WriteFile(tailPath, tail, 0600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	reopened.inspect = func(kind string, n int) {
		if kind == "expiry_page_read" {
			reads += n
		}
	}
	*now = now.Add(messageExpiryRetry)
	if err := reopened.expiryStep(ctx); err != nil || reads != 1 {
		t.Fatal("repair did not restart from the failed page", reads, err)
	}
	lastKey := s.key(actor, request.IdempotencyKey)
	if last, err := reopened.readRecord(ctx, lastKey); err != nil || last == nil || last.Profile != "messages-expired@1" || !last.Alias || last.ID != first.MessageID {
		t.Fatal("restored tail lost the exact acceptance alias", last, err)
	}
}

func TestMessagesExpiryRetainsFailedStartUntilItsAuditReceipt(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	sink := &recoveringNoticeSink{}
	h := &applicationsHost{messages: s}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	const receiver = "native-claude"
	if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	read := func() *messageRecord {
		t.Helper()
		row, err := h.messages.readRecord(ctx, key)
		if err != nil || row == nil {
			t.Fatal(row, err)
		}
		return row
	}
	token := read().Token
	start := messageStartAttempt{Resource: "app:claude/start:" + strings.Repeat("a", 64),
		Attempt: messageStartAttemptID(key, token), State: "refused", At: now.UnixMilli()}
	if err := s.updateMessageNotice(ctx, key, token, func(row *messageRecord) { row.Start = &start }); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Hour)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	if row := read(); row.Profile != "messages-expired@1" || len(row.Spec) != 0 || !messageStartAuditPending(row.Audit, row.Start) {
		t.Fatal("expiry lost the original failed start", row)
	}
	if err := h.flushMessageAudit(ctx, key, token); err != nil {
		t.Fatal(err)
	}
	stale := start
	stale.Delivery = messageStartDeliveredCopy
	err := s.markMessageStartAudit(ctx, key, token, stale)
	if row := read(); err != nil || row.Start == nil || row.Start.AuditDone {
		t.Fatal("a different start observation acknowledged the audit", err)
	}
	sink.fail = true
	*now = now.Add(messageExpiryRetry)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	err = h.progressMessages(ctx)
	if row := read(); err == nil || row.Start == nil || row.Start.AuditDone || len(s.expiry.progressRefs()) != 1 {
		t.Fatal("the live roster discarded a failed audit", err)
	}
	request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
	if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeUnknown || read().Token != token {
		t.Fatal("key reuse lost the pending start audit", got)
	}
	sink.fail = false
	err = h.progressMessages(ctx)
	if row := read(); err != nil || row.Start == nil || !row.Start.AuditDone {
		t.Fatal("the live audit owner did not save its exact receipt after expiry", err)
	}
	*now = now.Add(messageExpiryRetry)
	if err := s.expiryStep(ctx); err != nil || len(s.expiry.progressRefs()) != 0 {
		t.Fatal("the audited start stayed on the live roster", err)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	h.messages = reopened
	row := read()
	if row.Token != token || row.Start == nil || !row.Start.AuditDone || row.Start.Attempt != start.Attempt || row.Start.State != start.State {
		t.Fatal("reopening changed the durable start receipt", row)
	}
	if err := h.flushMessageStartAudit(ctx, key, row); err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, record := range sink.records {
		if record.Attrs["message_id"] == row.ID+":start" && record.Attrs["outcome"] == "receiver_start_refused" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatal("start audit was lost or replayed after its durable receipt", starts)
	}
}

func TestMessagesExpiryWorkerWaitsAfterPassBudget(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	const lifetime = time.Hour
	request.ExpiresUnixMs = s.now().Add(lifetime).UnixMilli()
	for _, name := range []string{"first-due", "second-due"} {
		request.IdempotencyKey, request.Subject = name, name
		if got := s.accept(t.Context(), actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
	}
	// Keep the clock moving while making both records due.
	const expiredClockOffset = 2 * time.Hour
	clock := s.now()
	started := time.Now()
	s.now = func() time.Time { return clock.Add(expiredClockOffset + time.Since(started)) }
	visits := make(chan time.Time, 3)
	type reportedRetry struct {
		message string
		at      time.Time
	}
	reports := make(chan reportedRetry, 1)
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	first := true
	s.inspect = func(kind string, _ int) {
		if kind == "expire_record" {
			select {
			case visits <- s.now():
			default:
			}
			if first {
				first = false
				<-release
			}
		}
	}
	// Cover the spent pass, one retry interval and three further pass budgets.
	const testBudget = 4*messageProgressBudget + messageExpiryRetry
	ctx, cancel := context.WithTimeout(t.Context(), testBudget)
	done := make(chan struct{})
	h := &applicationsHost{messages: s, ctx: ctx, report: func(err error) {
		s.expiry.mu.Lock()
		retry := s.expiry.passRetry
		s.expiry.mu.Unlock()
		select {
		case reports <- reportedRetry{err.Error(), retry}:
		default:
		}
	}}
	go func() { defer close(done); h.runMessageExpiry() }()
	t.Cleanup(func() { open(); cancel(); <-done })
	select {
	case <-visits:
	case <-ctx.Done():
		t.Fatal("the worker did not enter its first due record")
	}
	timer := time.NewTimer(messageProgressBudget)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("fixture did not spend the pass budget")
	}
	open()
	var retry time.Time
	select {
	case report := <-reports:
		if report.message != "messages: expiry cleanup unavailable: pass budget exceeded" {
			t.Fatal(report.message)
		}
		retry = report.at
	case <-ctx.Done():
		t.Fatal("the spent pass was not reported")
	}
	if retry.IsZero() {
		t.Fatal("the spent pass armed no retry deadline")
	}
	select {
	case actual := <-visits:
		if actual.Before(retry) {
			t.Fatal("the worker restarted during backoff", actual, retry)
		}
	case <-ctx.Done():
		t.Fatal("due records did not resume after backoff")
	}
}

func TestMessagesExpiryRecoversLegacyStartWithoutAnUnsettledHint(t *testing.T) {
	for _, mode := range []string{"marked", "detached", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, now, actor, request := messagesStoreFixture(t)
			sink := &recoveringNoticeSink{}
			h := &applicationsHost{messages: s, ctx: ctx}
			if err := h.configureMessageAudit(sink); err != nil {
				t.Fatal(err)
			}
			defer h.messageAudit.close()
			const receiver = "native-claude"
			actor.ObservedProgram = "native-codex-observed"
			got := s.accept(ctx, actor, receiver, request, false, "")
			if got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			key := s.key(actor, request.IdempotencyKey)
			read := func() *messageRecord {
				t.Helper()
				row, err := s.readRecord(ctx, key)
				if err != nil || row == nil {
					t.Fatal(row, err)
				}
				return row
			}
			token := read().Token
			if err := s.updateMessageNotice(ctx, key, token, func(row *messageRecord) {
				row.Start = &messageStartAttempt{Resource: "app:claude/start:" + strings.Repeat("a", 64),
					Attempt: messageDigest(key + "\x00" + token + "\x00receiver-start"), State: "refused", At: now.UnixMilli()}
			}); err != nil {
				t.Fatal(err)
			}
			const grace = 24 * time.Hour
			*now = now.Add(30 * grace)
			if err := s.expiryStep(ctx); err != nil {
				t.Fatal(err)
			}
			if err := h.flushMessageAudit(ctx, key, token); err != nil {
				t.Fatal(err)
			}
			original := read()
			if original.Profile != "messages-expired@1" || !messageStartAuditPending(original.Audit, original.Start) {
				t.Fatal("fixture did not keep the pending legacy audit", original)
			}
			// Write the valid legacy index shape that could already mark a
			// startup audit's tombstone as settled.
			headRaw, err := os.ReadFile(s.expiryHeadPath())
			if err != nil {
				t.Fatal(err)
			}
			head, err := readMessageExpiryHead(headRaw)
			if err != nil || head.First == "" {
				t.Fatal(head, err)
			}
			if settled, err := s.markExpiryEntry(ctx, messageExpiryItem{page: head.First,
				id: messageExpiryIdentity{key, token}, expires: original.ExpiresUnixMs}); err != nil || !settled {
				t.Fatal("legacy fixture did not mark its pointer", settled, err)
			}
			if mode == "detached" {
				if page, empty, err := s.pruneExpiryHead(ctx); err != nil || !empty || page != head.First {
					t.Fatal("legacy fixture did not detach the page", page, empty, err)
				}
				if err := os.Remove(s.expiryPagePath(head.First)); err != nil {
					t.Fatal(err)
				}
			}
			s, err = openMessageStore(filepath.Dir(s.dir), s.now)
			if err != nil {
				t.Fatal(err)
			}
			h.messages = s
			s.audit = h.messageAudit
			statePath := s.statePath(key, token)
			stateRaw, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			var state messageState
			if err := messageStoredJSON(stateRaw, &state); err != nil || state.Acceptance == nil {
				t.Fatal("fixture did not retain the current acceptance route", err)
			}
			writeFixture := func(path string, value any) {
				t.Helper()
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			collect := func() {
				t.Helper()
				if _, err := s.collectRetained(ctx, *now, grace); err != nil {
					t.Fatal(err)
				}
			}
			assertParked := func() {
				t.Helper()
				if failing := h.messageExpiryTick(""); failing == "" || len(sink.records) != 1 || read().Start.AuditDone {
					t.Fatal("contradictory recovery acknowledged an audit", failing, sink.records)
				}
				if _, scheduled := s.nextExpiry(); scheduled {
					t.Fatal("contradictory audit kept the expiry timer armed")
				}
				*now = now.Add(messageExpiryRetry)
				collect()
				if _, scheduled := s.nextExpiry(); scheduled {
					t.Fatal("an immediate observation rearmed a contradictory audit")
				}
				*now = now.Add(runtimeRecordInterval)
			}
			recordPath := s.recordPath(key)
			recordRaw, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			var expired messageExpiredRecord
			if err := messageStoredJSON(recordRaw, &expired); err != nil {
				t.Fatal(err)
			}
			permitProgram := actor.ObservedProgram
			switch mode {
			case "detached":
				if err := os.WriteFile(statePath, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
				request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
				if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeUnknown {
					t.Fatal("a pending detached audit allowed key reuse", got)
				}
				assertParked()
				// Before the redundant route was added, this was still a
				// valid retained state file. The earliest tombstones also
				// omitted the actor and could not name a permit subject.
				state.Acceptance = nil
				writeFixture(statePath, state)
				expired.Actor = messageActor{}
				permitProgram = ""
				expired.Audit.From = strings.Repeat("x", 4096)
				writeFixture(recordPath, expired)
				collect()
				assertParked()
				expired.Audit.From = original.Audit.From
				writeFixture(recordPath, expired)
			case "marked":
				// These route fields can be shaped independently of the
				// pointer's key, token, expiry and pair. They still cannot
				// change the sender's permit subject or the emitted route.
				state.Acceptance.Actor.ObservedProgram = "native-other"
				state.Acceptance.Context = "other"
				writeFixture(statePath, state)
				collect()
				assertParked()
				if err := os.WriteFile(statePath, stateRaw, 0600); err != nil {
					t.Fatal(err)
				}
				expired.Start.Attempt = strings.Repeat("b", 64)
				writeFixture(recordPath, expired)
				collect()
				assertParked()
				expired.Start.Attempt = original.Start.Attempt
				expired.Start.Resource = "app:codex/start:" + strings.Repeat("a", 64)
				writeFixture(recordPath, expired)
				collect()
				assertParked()
				if err := os.WriteFile(recordPath, recordRaw, 0600); err != nil {
					t.Fatal(err)
				}
			case "mixed":
				// These releases preserved the full Acceptance route in
				// state but omitted Actor and ContextID from the tombstone.
				var legacy map[string]json.RawMessage
				if err := json.Unmarshal(recordRaw, &legacy); err != nil {
					t.Fatal(err)
				}
				delete(legacy, "Actor")
				delete(legacy, "ContextID")
				writeFixture(recordPath, legacy)
				permitProgram = ""
				state.Acceptance.Audit.FromContext = "other"
				writeFixture(statePath, state)
				collect()
				assertParked()
				if err := os.WriteFile(statePath, stateRaw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			collect()
			if row := read(); row.Token != token || !messageStartAuditPending(row.Audit, row.Start) || !retentionPresent(t, statePath) {
				t.Fatal("retention removed unresolved audit custody", row)
			}
			sink.fail = true
			failing := h.messageExpiryTick("")
			if failing == "" || len(sink.records) != 1 || read().Start.AuditDone {
				t.Fatal("failed sink acknowledged audit", failing, sink.records)
			}
			if _, err := s.collectRetained(ctx, *now, grace); err != nil || !retentionPresent(t, statePath) || read().Start.AuditDone {
				t.Fatal("failed sink released audit custody", err)
			}
			sink.fail = false
			*now = now.Add(messageExpiryRetry)
			contended := make(chan string, 1)
			h.messageAuditMu.Lock()
			go func() { contended <- h.messageExpiryTick(failing) }()
			wait := time.NewTimer(messageProgressBudget)
			select {
			case result := <-contended:
				wait.Stop()
				h.messageAuditMu.Unlock()
				if result != failing || len(sink.records) != 1 || read().Start.AuditDone {
					t.Fatal("a contended owner cleared the failure or acknowledged the audit", result, sink.records)
				}
			case <-wait.C:
				h.messageAuditMu.Unlock()
				<-contended
				t.Fatal("expiry waited for the contended audit owner")
			}
			*now = now.Add(messageExpiryRetry)
			if status := h.messageExpiryTick(failing); status != "" {
				t.Fatal("recover legacy audit", status)
			}
			if row := read(); row.Token != token || row.Start == nil || !row.Start.AuditDone || row.Start.Attempt != original.Start.Attempt {
				t.Fatal("recovery lost the exact audit receipt", row)
			}
			if len(sink.records) != 2 || sink.records[1].Attrs["message_id"] != original.ID+":start" ||
				sink.records[1].Attrs["outcome"] != "receiver_start_refused" || sink.records[1].Attrs["content_hmac"] != original.Audit.Digest ||
				sink.records[1].Attrs["permit_program"] != permitProgram || sink.records[1].Attrs["to_context"] != request.Context {
				t.Fatal("recovery did not append the original attributed result", sink.records)
			}
			if mode == "detached" {
				request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
				if next := s.accept(ctx, actor, receiver, request, false, ""); next.Outcome != msg.OutcomeSent || next.MessageID == got.MessageID {
					t.Fatal("checked legacy receipt did not release key reuse", next)
				}
				s.queueLegacyMessageStart(key, original)
				if failing := h.messageExpiryTick(""); failing != "" || len(sink.records) != 2 || read().Token == token {
					t.Fatal("a stale recovery touched the newer acceptance", failing, sink.records)
				}
			} else {
				if _, err := s.collectRetained(ctx, *now, grace); err != nil || retentionPresent(t, s.recordPath(key)) || retentionPresent(t, statePath) {
					t.Fatal("retention did not reclaim the settled record and state", err)
				}
			}
		})
	}
}

func TestMessagesExpiryReachableHintChecksRetainedStartDestination(t *testing.T) {
	ctx := t.Context()
	s, now, actor, request := messagesStoreFixture(t)
	sink := &messageAuditSink{}
	h := &applicationsHost{messages: s, ctx: ctx}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	const receiver = "native-claude"
	if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	read := func() *messageRecord {
		t.Helper()
		row, err := s.readRecord(ctx, key)
		if err != nil || row == nil {
			t.Fatal(row, err)
		}
		return row
	}
	token := read().Token
	const grace = 24 * time.Hour
	digest := strings.Repeat("a", 64)
	start := messageStartAttempt{Resource: "app:claude/start:" + digest,
		Attempt: messageStartAttemptID(key, token), State: "refused", At: now.UnixMilli()}
	if err := s.updateMessageNotice(ctx, key, token, func(row *messageRecord) { row.Start = &start }); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30 * grace)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.flushMessageAudit(ctx, key, token); err != nil {
		t.Fatal(err)
	}
	original := read()
	if original.Profile != "messages-expired@1" || !messageStartAuditPending(original.Audit, original.Start) {
		t.Fatal("fixture did not retain the expired Start", original)
	}
	recordPath := s.recordPath(key)
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	// An older tombstone could omit the actor while keeping its Acceptance
	// route. Leave the reachable hint and actual route otherwise untouched.
	delete(legacy, "Actor")
	delete(legacy, "ContextID")
	writeStart := func(resource string) {
		t.Helper()
		start.Resource = resource
		encoded, err := json.Marshal(start)
		if err != nil {
			t.Fatal(err)
		}
		legacy["Start"] = encoded
		data, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeStart("app:codex/start:" + digest)
	s, err = openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	h.messages = s
	if err := s.expiryStep(ctx); err != nil || len(s.expiry.progressRefs()) != 1 {
		t.Fatal("the reachable hint did not enter the live roster", err)
	}
	if err := h.progressMessages(ctx); !errors.Is(err, errLegacyStartAuditContradiction) || len(sink.records) != 1 || read().Start.AuditDone {
		t.Fatal("live progress appended the wrong destination", err, sink.records)
	}
	if _, err := s.collectRetained(ctx, *now, grace); err != nil || !retentionPresent(t, s.statePath(key, token)) {
		t.Fatal("retention removed pending startup evidence", err)
	}
	*now = now.Add(messageExpiryRetry)
	if err := s.expiryStep(ctx); err != nil {
		t.Fatal(err)
	}
	if at, scheduled := s.nextExpiry(); !scheduled || !at.After(*now) || at.Before(now.Add(runtimeRecordInterval-messageExpiryRetry)) {
		t.Fatal("held hint retried on the ordinary expiry cadence", at, scheduled)
	}
	if err := h.progressMessages(ctx); err != nil || len(sink.records) != 1 || read().Start.AuditDone {
		t.Fatal("parked startup proof ran again", err, sink.records)
	}
	writeStart(original.Start.Resource)
	*now = now.Add(runtimeRecordInterval)
	if err := h.progressMessages(ctx); err != nil || !read().Start.AuditDone || len(sink.records) != 2 {
		t.Fatal("live progress did not save the checked startup receipt", err, sink.records)
	}
	row := sink.records[1].Attrs
	if row["message_id"] != original.ID+":start" || row["permit_program"] != "" || row["permit_resource"] != original.Start.Resource {
		t.Fatal("the startup row changed retained authority", row)
	}
	if err := s.expiryStep(ctx); err != nil || len(s.expiry.progressRefs()) != 0 {
		t.Fatal("the checked startup receipt did not settle the reachable hint", err)
	}
}
