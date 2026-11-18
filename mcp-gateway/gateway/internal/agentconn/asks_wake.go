package agentconn

import (
	"context"
	"fmt"
	"log"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// asksWakeWaitMs bounds one held Messages watch while this connection's
// program is an enrolled answerer. A new answerable Asks occurrence then
// reaches the chat's wake path within about 15 seconds (ASK-R14).
const asksWakeWaitMs = 15000
const maxTrackedAsksWakeIDs = 1024

// asksWakeState keeps the answerable Asks occurrences one connection last
// listed. A key combines the connection's first observation time and an
// occurrence introduction ordinal so later introductions sort byte by byte.
type asksWakeState struct {
	epoch int64
	count int64
	seen  map[string]int64
}

// keys applies one observation under the connection's Asks read lock.
// A partial page adds known IDs without retiring any absent ID. Only a
// complete page can prove whether prior coverage is still present.
func (s *asksWakeState) keys(ids []string, complete bool, now func() time.Time) (oldest, newest string) {
	if s.epoch == 0 {
		s.epoch = now().UnixMilli()
	}
	current := make(map[string]int64, len(ids))
	var first, last int64
	for _, id := range ids {
		ordinal := current[id]
		if ordinal == 0 {
			ordinal = s.seen[id]
		}
		if ordinal == 0 {
			s.count++
			ordinal = s.count
		}
		current[id] = ordinal
		if first == 0 || ordinal < first {
			first = ordinal
		}
		last = max(last, ordinal)
	}
	if complete {
		s.seen = current
	} else {
		if s.seen == nil {
			s.seen = make(map[string]int64)
		}
		for id, ordinal := range current {
			if s.seen[id] != 0 || len(s.seen) < maxTrackedAsksWakeIDs {
				s.seen[id] = ordinal
			}
		}
	}
	if len(current) == 0 {
		return "", ""
	}
	if complete {
		oldest = fmt.Sprintf("%013d.%010d", s.epoch, first)
	}
	return oldest, fmt.Sprintf("%013d.%010d", s.epoch, last)
}

// MessagesWatch adds the Asks wake key (ASK-R14) to the chat's own headers
// observation. Only the adapter's plain observation carries it; turn signals,
// health claims and wake reservations stay Messages-only.
func (b *messagesBackend) MessagesWatch(ctx context.Context, in gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error) {
	if longWatch(in) {
		if receiver, ok := b.chatBodyBackend(ctx); ok && receiver != b && b.headerSessions != nil {
			return b.watchParked(ctx, receiver, in), nil
		}
		in.WaitMs = headersLegacyWaitMs
	}
	observeAsks := in.Turn == "" && in.Health == "" && in.ReserveWake == ""
	if observeAsks && in.WaitMs > asksWakeWaitMs {
		answerer := b.asksEnrollment(ctx) == rights.DecisionOutcomePermitted.String()
		if answerer {
			in.WaitMs = asksWakeWaitMs
		}
	}
	out, err := b.messagesWatch(ctx, in)
	read := err == nil && out.Outcome.String() == "page"
	if ctx.Err() == nil {
		b.noteMessagesPage(read, read && out.Revision != in.Revision)
	}
	if read {
		if observeAsks {
			b.readAsksWake(ctx, &out.WatchMetadata)
		}
		if out.Reason == "" {
			// Publish the live mark after the watch's last blocking
			// observation. Its approval must match this response. A prompt-id
			// question asks about that step's prompt, not the old turn mark.
			turn := b.turnBackend()
			if in.PromptID != "" {
				out.PeerFullTools, out.ReplyOnlySender, out.ReplyOnlyReason = turn.promptLimit(ctx, in.PromptID)
			} else {
				out.PeerFullTools, out.ReplyOnlySender = turn.peerFullTools(ctx, true)
			}
		}
	}
	return out, err
}

// AsksAnswering is false for connector helpers on the existing answering
// service (question 32). The private launcher hold still supports A-1.
func (b *messagesBackend) AsksAnswering() bool { return false }

// asksEnrollment returns the native decision word or an unknown result. A
// connection whose answerer is not bound reads not_granted.
func (b *messagesBackend) asksEnrollment(ctx context.Context) string {
	if b.asksAccess == nil || b.responder == nil {
		return ""
	}
	if !b.asksAnswering {
		return rights.DecisionOutcomeNotGranted.String()
	}
	b.asksEnrollMu.Lock()
	held := b.asksEnrollHeld
	b.asksEnrollMu.Unlock()
	if held {
		return ""
	}
	access, err := b.asksAccess(ctx)
	if ctx.Err() != nil {
		return ""
	}
	b.noteAsksEnrollment(err)
	if err != nil {
		return ""
	}
	return access
}

// noteAsksEnrollment records whether the enrollment read answered. An
// unanswered read holds later reads until asksEnrollmentChanged, and each
// change between answered and unanswered writes one log line.
func (b *messagesBackend) noteAsksEnrollment(err error) {
	b.asksEnrollMu.Lock()
	defer b.asksEnrollMu.Unlock()
	unread := err != nil
	b.asksEnrollHeld = unread
	if unread == b.asksEnrollUnread {
		return
	}
	b.asksEnrollUnread = unread
	if unread {
		log.Printf("asks wake: enrollment unread: %v; next read follows an Asks or Messages change", err)
	} else {
		log.Print("asks wake: enrollment read again")
	}
}

// noteMessagesPage releases a held enrollment read after a changed Messages
// page or the first page after a watch that ended without one, such as a
// runtime restart.
func (b *messagesBackend) noteMessagesPage(read, changed bool) {
	b.asksEnrollMu.Lock()
	defer b.asksEnrollMu.Unlock()
	if !read {
		b.asksMessagesFailed = true
		return
	}
	if changed || b.asksMessagesFailed {
		b.asksEnrollHeld = false
	}
	b.asksMessagesFailed = false
}

// asksEnrollmentChanged releases a held enrollment read after an Asks
// Observe event.
func (b *messagesBackend) asksEnrollmentChanged() {
	b.asksEnrollMu.Lock()
	b.asksEnrollHeld = false
	b.asksEnrollMu.Unlock()
}

// asksWakeFlight is one Asks observation in progress. A Watch that finds it
// running receives its result when it ends.
type asksWakeFlight struct {
	done chan struct{}
	meta gateway.WatchMetadata
}

// readAsksWake adds this connection's Asks wake metadata to out. Concurrent
// Watch calls may complete Messages in a different order; one observation
// owns the Asks snapshot and state update at a time, and a Watch that arrives
// during it shares its result within its own deadline.
func (b *messagesBackend) readAsksWake(ctx context.Context, out *gateway.WatchMetadata) {
	b.readAsksWakeFrom(ctx, out, nil)
}

// An Observe event supplies its own ListWaiting result. Its snapshot starts
// after any previously running read, so it can observe the triggering change.
func (b *messagesBackend) readAsksWakeFrom(ctx context.Context, out *gateway.WatchMetadata, waiting *waitwire.WaitingPage) bool {
	if waiting != nil {
		b.asksEnrollmentChanged()
	}
	f := &asksWakeFlight{done: make(chan struct{})}
	for ctx.Err() == nil {
		b.asksFlightMu.Lock()
		current := b.asksFlight
		if current == nil {
			b.asksFlight = f
			b.asksFlightMu.Unlock()
			defer func() {
				b.asksFlightMu.Lock()
				b.asksFlight = nil
				close(f.done)
				b.asksFlightMu.Unlock()
			}()
			changed := b.observeAsksWake(ctx, &f.meta, waiting)
			copyAsksWake(out, &f.meta)
			return changed
		}
		b.asksFlightMu.Unlock()
		select {
		case <-current.done:
			if waiting == nil {
				copyAsksWake(out, &current.meta)
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
	return false
}

func copyAsksWake(out, from *gateway.WatchMetadata) {
	out.AsksWake, out.OldestAsksWake, out.WaitingAsksWake = from.AsksWake, from.OldestAsksWake, from.WaitingAsksWake
	out.AnswerableAsks, out.WaitingAsks = from.AnswerableAsks, from.WaitingAsks
}

// observeAsksWake lists what the service lets this program answer now:
// routine first-use questions about other programs (ASK-R5) and shared
// options of ordinary choices (ASK-R9). Only IDs enter the key.
func (b *messagesBackend) observeAsksWake(ctx context.Context, out *gateway.WatchMetadata, waiting *waitwire.WaitingPage) bool {
	if !b.admitAsksWakeRead(ctx, out) {
		return false
	}
	responder, err := b.AsksResponder(ctx)
	if err != nil {
		log.Printf("asks wake: responder unavailable: %v", err)
		return false
	}
	questions, err := responder.ListAnswerableContext(ctx, "", 64)
	questionsRead := err == nil && questions.Outcome == asks.OperatorPageOutcomePage
	if !questionsRead {
		log.Printf("asks wake: questions unread: %v %v", questions.Outcome, err)
		questions = asks.OperatorPage{}
	}
	choices, err := responder.ListChoicesContext(ctx, "", 64)
	choicesRead := err == nil && choices.Outcome == asks.OperatorPageOutcomePage
	if !choicesRead {
		log.Printf("asks wake: choices unread: %v %v", choices.Outcome, err)
		choices = asks.AnswerableChoicePage{}
	}
	complete := questionsRead && questions.Complete && choicesRead && choices.Complete
	ids := make([]string, 0, len(questions.Records)+len(choices.Choices))
	questionIDs := make(map[string]struct{}, len(questions.Records))
	for _, q := range questions.Records {
		questionIDs[q.ID] = struct{}{}
		ids = append(ids, "question:"+q.ID)
	}
	for _, c := range choices.Choices {
		ids = append(ids, "choice:"+c.ID)
	}
	var waitingIDs []string
	waitingComplete := waiting == nil && b.waitingAsks != nil && questionsRead && questions.Complete && len(questionIDs) == 0
	if waiting == nil && b.waitingAsks != nil && len(questionIDs) > 0 {
		page, err := b.waitingAsks(ctx)
		if err == nil {
			waiting = &page
		}
	}
	if questionsRead && waiting != nil && waiting.Outcome == waitwire.OutcomePage {
		waitingComplete = questions.Complete && waiting.Complete
		for _, id := range waiting.IDs {
			if _, ok := questionIDs[id]; ok {
				waitingIDs = append(waitingIDs, id)
				delete(questionIDs, id)
			}
		}
	}
	if !b.admitAsksWakeRead(ctx, out) {
		return false
	}
	// A partial read can add known occurrences. Only full coverage can
	// retire old ordinals or authoritatively clear a previously seen set.
	contributed := len(ids) > 0 || complete && len(b.asksWake.seen) > 0 ||
		len(waitingIDs) > 0 || waitingComplete && len(b.asksWaitingWake.seen) > 0
	if complete || len(ids) > 0 {
		out.OldestAsksWake, out.AsksWake = b.asksWake.keys(ids, complete, time.Now)
		out.AnswerableAsks = new(int64(len(ids)))
	}
	if waitingComplete || len(waitingIDs) > 0 {
		_, out.WaitingAsksWake = b.asksWaitingWake.keys(waitingIDs, waitingComplete, time.Now)
		out.WaitingAsks = new(int64(len(waitingIDs)))
	}
	return contributed
}

func (b *messagesBackend) admitAsksWakeRead(ctx context.Context, out *gateway.WatchMetadata) bool {
	switch b.asksEnrollment(ctx) {
	case rights.DecisionOutcomeDenied.String(), rights.DecisionOutcomeNotGranted.String(), rights.DecisionOutcomeForbidden.String():
		b.asksWake.keys(nil, true, time.Now)
		b.asksWaitingWake.keys(nil, true, time.Now)
		out.AnswerableAsks, out.WaitingAsks = new(int64(0)), new(int64(0))
		out.AsksWake, out.OldestAsksWake, out.WaitingAsksWake = "", "", ""
	case rights.DecisionOutcomePermitted.String():
		return true
	}
	return false
}

func nativeWaitingAsks(machine *client.Machine) func(context.Context) (waitwire.WaitingPage, error) {
	return func(ctx context.Context) (waitwire.WaitingPage, error) {
		binding, err := machine.ResolveService(ctx, client.AsksResponderWaitContract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			return waitwire.WaitingPage{}, err
		}
		return asksclient.NewResponderWaitWithTransport(binding.Transport()).ListWaitingContext(ctx, "", 64)
	}
}
