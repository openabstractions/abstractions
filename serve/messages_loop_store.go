package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

const (
	messageLoopDefault     = 24
	messageLoopLimit       = 32 << 10
	messageLoopReportLimit = 16
	// Counter custody is optional. It bounds the counter of a caller
	// without a deadline; messageLoopContext leaves a dated caller's other
	// three quarters to the existing canonical acceptance owner.
	messageLoopMaxWait = 250 * time.Millisecond
)

var errMessageReplyLoop = errors.New("messages: reply loop")

type messageLoopEndpoint struct {
	Program, Application, Context string
}

type messageLoopConversation struct {
	Account, Thread string
	First, Second   messageLoopEndpoint
}

type messageLoopStop struct {
	Pair, Conversation, StopID                                       string
	FirstApplication, SecondApplication, FirstContext, SecondContext string
	StoppedAt                                                        int64
	Replies                                                          int
}

type messageLoopProgress struct {
	Count  int
	Bodies []string
}

type messageLoopPending struct {
	Key, Token string
	ExpiresAt  int64
	messageLoopProgress
}

type messageLoopState struct {
	Profile, Owner string
	Conversation   messageLoopConversation
	Epochs         [2]string
	ExpiresAt      int64
	messageLoopProgress
	Stop    *messageLoopStop
	Pending *messageLoopPending
	Reports []messageLoopStop
}

type messageLoopAction struct {
	conversation               messageLoopConversation
	limit                      int
	reset                      bool
	body, parent               string
	parentExpiresAt, expiresAt int64
}

func loopProgram(program string) string {
	// Callers supply the kept Program. Normalization only aligns native
	// spelling across the two directions and does not prove a program.
	return identity.NormalizeSubjectProgram(program)
}

func messageLoopPairKey(firstProgram, secondProgram string) string {
	a, b := loopProgram(firstProgram), loopProgram(secondProgram)
	if b < a {
		a, b = b, a
	}
	return messageDigest(a + "\x00" + b)
}

func messageLoopEndpointKey(p messageLoopEndpoint) string { return p.Program + "\x00" + p.Context }

func (c messageLoopConversation) key() string {
	return messageDigest(c.Account + "\x00" + c.Thread + "\x00" + messageLoopEndpointKey(c.First) + "\x00" + messageLoopEndpointKey(c.Second))
}

func (s *messageStore) loopDir() string { return filepath.Join(s.dir, "loops") }
func (s *messageStore) loopPath(key string) string {
	return filepath.Join(s.loopDir(), "conversations", key[:2], key+".json")
}

func (s *messageStore) loopStopDir() string {
	return filepath.Join(s.loopDir(), "stops")
}

func (s *messageStore) loopStopPath(key string) string {
	return filepath.Join(s.loopStopDir(), key+".json")
}

type messageLoopEpoch struct {
	Token     string
	ExpiresAt int64
}

func (s *messageStore) loopEpochPath(account, program, contextName string) string {
	key := messageDigest(account + "\x00" + loopProgram(program) + "\x00" + contextName)
	return filepath.Join(s.loopDir(), "chats", key[:2], key+".json")
}

func (s *messageStore) loopEpochs(ctx context.Context, c messageLoopConversation) ([2]string, error) {
	var result [2]string
	for i, endpoint := range []messageLoopEndpoint{c.First, c.Second} {
		raw, err := cas.ReadLimitContext(ctx, s.loopEpochPath(c.Account, endpoint.Program, endpoint.Context), 128)
		if err != nil {
			return result, err
		}
		if raw != nil {
			epoch, err := readMessageLoopEpoch(raw)
			if err != nil {
				return result, err
			}
			if epoch.ExpiresAt > s.now().UnixMilli() {
				result[i] = epoch.Token
			}
		}
	}
	return result, nil
}

func readMessageLoopEpoch(raw []byte) (messageLoopEpoch, error) {
	var epoch messageLoopEpoch
	if messageStoredJSON(raw, &epoch) != nil || !oasetup.AgentHex(epoch.Token, 24) || epoch.ExpiresAt <= 0 {
		return epoch, errors.New("messages: invalid person turn marker")
	}
	return epoch, nil
}

// A missing generation may have aged out. Only a distinct positive turn
// marker resets a conversation. Its earlier accepted messages have expired.
func messageLoopEpochChanged(previous, current [2]string) bool {
	for i, token := range current {
		if token != "" && token != previous[i] {
			return true
		}
	}
	return false
}

// The native person-turn owner supplies the authenticated, live chat. A
// peer request, a wake ending, or a display label is not a person turn.
func (s *messageStore) resetMessageLoopsForChat(ctx context.Context, account, program, contextName string) error {
	if account == "" || program == "" || !applicationContextName.MatchString(contextName) {
		return errors.New("messages: person turn has no exact chat")
	}
	token, err := applicationToken()
	if err != nil {
		return err
	}
	ctx, cancel := messageLoopContext(ctx)
	defer cancel()
	err = cas.ChangeLimitContext(ctx, s.loopEpochPath(account, program, contextName), 128, func([]byte) ([]byte, error) {
		return json.Marshal(messageLoopEpoch{Token: token, ExpiresAt: s.now().UnixMilli() + messageSendLifetimeMs})
	})
	if err == nil {
		s.advance()
	}
	return err
}

// messageLoopContext gives the counter a quarter of the caller's remaining
// time. The other direction of a conversation holds the counter's guard
// through its whole publication, and that takes longer on a busy machine.
// A caller without a deadline gives the counter messageLoopMaxWait.
func messageLoopContext(ctx context.Context) (context.Context, context.CancelFunc) {
	budget := messageLoopMaxWait
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline) / 4
	}
	return context.WithTimeout(ctx, budget)
}

func messageLoopUnavailable() {
	log.Print("WARN messages: reply loop counter unavailable")
}

func (s *messageStore) loopBodyDigest(body string) string {
	folded := strings.Map(func(r rune) rune {
		smallest := r
		for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
			smallest = min(smallest, other)
		}
		return smallest
	}, strings.Join(strings.Fields(body), " "))
	return messageDigest(s.ownerNonce + "\x00message-loop-body\x00" + folded)
}

func (s *messageStore) prepareMessageLoop(ctx context.Context, actor messageActor, receiver string, request msg.SendRequest, thread string, held bool) *messageLoopAction {
	if held || actor.Remote != nil || request.PeerKey != "" || request.ReplyTo == "" ||
		request.Withdraw != "" || thread == "" {
		return nil
	}
	ctx, cancel := messageLoopContext(ctx)
	defer cancel()
	parent, _, err := s.readByID(ctx, request.ReplyTo)
	if err != nil {
		messageLoopUnavailable()
		return nil
	}
	if parent == nil || parent.Actor.Remote != nil || parent.ContextID != thread ||
		parent.Actor.Account != actor.Account || parent.Actor.returnContext() != request.Context ||
		request.To != "app:"+parent.Actor.Application {
		return nil
	}
	original, err := decodeRetainedMessageRequest(parent.Spec)
	if err != nil {
		messageLoopUnavailable()
		return nil
	}
	if original.Context != actor.returnContext() {
		return nil
	}
	asker, err := s.inboxProgramCounts(ctx, actor.Account, receiver, request.Context, parent.Actor.Program)
	if err != nil {
		messageLoopUnavailable()
		return nil
	}
	answerer, err := s.inboxProgramCounts(ctx, actor.Account, actor.Program, original.Context, parent.Receiver)
	if err != nil {
		messageLoopUnavailable()
		return nil
	}
	if !asker || !answerer {
		return nil
	}
	if original.Kind != msg.KindNote && original.Kind != msg.KindReply && original.Kind != msg.KindQuestion {
		return nil
	}
	a := messageLoopEndpoint{Program: loopProgram(actor.Program), Application: actor.Application, Context: actor.returnContext()}
	b := messageLoopEndpoint{Program: loopProgram(receiver), Application: parent.Actor.Application, Context: request.Context}
	if messageLoopEndpointKey(a) > messageLoopEndpointKey(b) {
		a, b = b, a
	}
	limit := messageLoopDefault
	if s.loopLimit != nil {
		limit, err = s.loopLimit(ctx, messageLoopPairKey(a.Program, b.Program))
		if err != nil || !validMessageLoopLimit(limit) {
			messageLoopUnavailable()
			return nil
		}
	}
	return &messageLoopAction{conversation: messageLoopConversation{actor.Account, thread, a, b},
		limit: limit, reset: original.Kind == msg.KindQuestion || original.AnswerByUnixMs != 0,
		body: s.loopBodyDigest(request.Body), parent: s.loopBodyDigest(original.Body),
		parentExpiresAt: parent.ExpiresUnixMs, expiresAt: max(parent.ExpiresUnixMs, request.ExpiresUnixMs)}
}

func validMessageLoopLimit(limit int) bool {
	switch limit {
	case 0, 6, 12, 24:
		return true
	default:
		return false
	}
}

func validLoopProgress(p messageLoopProgress) bool {
	if p.Count < 0 || p.Count > 24 || len(p.Bodies) > 4 {
		return false
	}
	for _, hash := range p.Bodies {
		if !oasetup.AgentHex(hash, 32) {
			return false
		}
	}
	return true
}

var errMessageLoopInvalid = errors.New("messages: invalid reply loop record")

func (s *messageStore) readLoopState(ctx context.Context, key string) (*messageLoopState, error) {
	raw, err := cas.ReadLimitContext(ctx, s.loopPath(key), messageLoopLimit)
	if errors.Is(err, cas.ErrTooLarge) {
		return nil, errMessageLoopInvalid
	}
	if err != nil || raw == nil {
		return nil, err
	}
	var row messageLoopState
	if messageStoredJSON(raw, &row) != nil || row.Profile != "messages-reply-loop@1" || row.Owner != s.ownerNonce ||
		row.Conversation.key() != key || row.ExpiresAt <= 0 || !validLoopProgress(row.messageLoopProgress) || len(row.Reports) > messageLoopReportLimit {
		return nil, errMessageLoopInvalid
	}
	for _, endpoint := range []messageLoopEndpoint{row.Conversation.First, row.Conversation.Second} {
		if endpoint.Program == "" || !providerName.MatchString(endpoint.Application) || !applicationContextName.MatchString(endpoint.Context) {
			return nil, errMessageLoopInvalid
		}
	}
	for _, epoch := range row.Epochs {
		if epoch != "" && !oasetup.AgentHex(epoch, 24) {
			return nil, errMessageLoopInvalid
		}
	}
	if row.Stop != nil && !row.validStop(key, *row.Stop) {
		return nil, errMessageLoopInvalid
	}
	for _, stop := range row.Reports {
		if !row.validStop(key, stop) {
			return nil, errMessageLoopInvalid
		}
	}
	if p := row.Pending; p != nil && (!oasetup.AgentHex(p.Key, 32) || !oasetup.AgentHex(p.Token, 24) || p.ExpiresAt <= 0 || !validLoopProgress(p.messageLoopProgress)) {
		return nil, errMessageLoopInvalid
	}
	return &row, nil
}

func (r *messageLoopState) validStop(key string, stop messageLoopStop) bool {
	c := r.Conversation
	return stop.Conversation == key && oasetup.AgentHex(stop.StopID, 24) && stop.StoppedAt > 0 &&
		stop.Replies > 0 && validMessageLoopLimit(stop.Replies) && stop.Pair == messageLoopPairKey(c.First.Program, c.Second.Program) &&
		stop.FirstContext == c.First.Context && stop.SecondContext == c.Second.Context &&
		providerName.MatchString(stop.FirstApplication) && providerName.MatchString(stop.SecondApplication)
}

// The conversation guard serializes both directions, including another
// runtime process. Its callback can write the separate bounded counter,
// then publish under the already-held pair and queue custody.
func (s *messageStore) withMessageLoop(ctx context.Context, key string, use func() error) error {
	// One guard per hash shard avoids an orphan guard per conversation.
	path := filepath.Join(s.loopDir(), "guards", key[:2]+".json")
	return cas.ChangeLimitContext(ctx, path, 4096, func(raw []byte) ([]byte, error) { return raw, use() })
}

func (s *messageStore) writeLoopState(ctx context.Context, key string, row *messageLoopState) error {
	indexed := row.Stop != nil || len(row.Reports) != 0
	if indexed {
		// Write the derived marker first. It has no authority without the
		// exact committed counter record.
		if err := cas.ChangeLimitContext(ctx, s.loopStopPath(key), 128, func([]byte) ([]byte, error) {
			return []byte(s.ownerNonce), nil
		}); err != nil {
			return err
		}
	}
	err := cas.ChangeLimitContext(ctx, s.loopPath(key), messageLoopLimit, func([]byte) ([]byte, error) { return json.Marshal(row) })
	if err == nil && !indexed {
		if os.Remove(s.loopStopPath(key)) == nil {
			_, _ = removeStaleLock(ctx, s.loopStopPath(key))
		}
	}
	return err
}

func (s *messageStore) recoverMessageLoop(ctx context.Context, row *messageLoopState) error {
	if p := row.Pending; p != nil {
		r, err := s.readRecord(ctx, p.Key)
		if err != nil {
			return err
		}
		if r != nil && r.Token == p.Token {
			row.messageLoopProgress, row.Stop = p.messageLoopProgress, nil
			row.ExpiresAt = max(row.ExpiresAt, p.ExpiresAt)
		}
		row.Pending = nil
	}
	return nil
}

func (a *messageLoopAction) next(row *messageLoopState) messageLoopProgress {
	bodies := append([]string{}, row.Bodies...)
	if len(bodies) == 0 {
		bodies = append(bodies, a.parent)
	}
	count := row.Count
	if a.reset || a.limit == 0 {
		count = 0
	} else {
		increment := 1
		for _, old := range bodies {
			if old == a.body {
				increment = 2
				break
			}
		}
		count = min(24, count+increment)
	}
	bodies = append(bodies, a.body)
	if len(bodies) > 4 {
		bodies = bodies[len(bodies)-4:]
	}
	return messageLoopProgress{Count: count, Bodies: bodies}
}

func (s *messageStore) publishWithMessageLoop(ctx context.Context, a *messageLoopAction, key, token string, publish func() error) (int, error) {
	if a == nil {
		return 0, publish()
	}
	loopCtx, cancel := messageLoopContext(ctx)
	defer cancel()
	conversation := a.conversation.key()
	called, stopped := false, 0
	var publishErr, counterErr error
	err := s.withMessageLoop(loopCtx, conversation, func() error {
		epochs, err := s.loopEpochs(loopCtx, a.conversation)
		if err != nil {
			return err
		}
		row, err := s.readLoopState(loopCtx, conversation)
		if err != nil {
			return err
		}
		if row == nil && a.reset {
			// A work reply has no previous counter to reset. Its own body
			// can seed the next exchange when read as that reply's parent.
			called = true
			publishErr = publish()
			return publishErr
		}
		if row == nil {
			row = &messageLoopState{Profile: "messages-reply-loop@1", Owner: s.ownerNonce, Conversation: a.conversation, Epochs: epochs}
		}
		if err = s.recoverMessageLoop(loopCtx, row); err != nil {
			return err
		}
		if messageLoopEpochChanged(row.Epochs, epochs) || row.ExpiresAt <= s.now().UnixMilli() {
			row.Epochs, row.messageLoopProgress, row.Stop = epochs, messageLoopProgress{}, nil
		}
		row.ExpiresAt = max(row.ExpiresAt, a.parentExpiresAt)
		next := a.next(row)
		if !a.reset && a.limit > 0 && next.Count >= a.limit {
			if row.Stop != nil && row.Count >= a.limit {
				stopped = a.limit
				return nil
			}
			if len(row.Reports) >= messageLoopReportLimit {
				return errors.New("messages: reply loop activity pending")
			}
			stop := messageLoopStop{Pair: messageLoopPairKey(a.conversation.First.Program, a.conversation.Second.Program),
				Conversation: conversation, StopID: token, StoppedAt: s.now().UnixMilli(), Replies: a.limit,
				FirstApplication: a.conversation.First.Application, SecondApplication: a.conversation.Second.Application,
				FirstContext: a.conversation.First.Context, SecondContext: a.conversation.Second.Context}
			row.Stop = &stop
			row.Reports = append(row.Reports, stop)
			row.messageLoopProgress = next
			if err = s.writeLoopState(loopCtx, conversation, row); err != nil {
				return err
			}
			stopped = a.limit
			s.loopReportsDirty.Store(true)
			s.progress.publish(false, true)
			s.advance()
			return nil
		}
		row.Pending = &messageLoopPending{Key: key, Token: token, ExpiresAt: a.expiresAt, messageLoopProgress: next}
		if err = s.writeLoopState(loopCtx, conversation, row); err != nil {
			return err
		}
		called = true
		publishErr = publish()
		if publishErr != nil {
			return publishErr
		}
		row.messageLoopProgress, row.Stop, row.Pending = next, nil, nil
		row.ExpiresAt = max(row.ExpiresAt, a.expiresAt)
		commitCtx, finish := messageLoopContext(ctx)
		defer finish()
		counterErr = s.writeLoopState(commitCtx, conversation, row)
		return counterErr
	})
	if called {
		if counterErr != nil {
			messageLoopUnavailable()
		}
		return 0, publishErr
	}
	if stopped != 0 {
		return stopped, nil
	}
	if err != nil {
		messageLoopUnavailable()
	}
	return 0, publish()
}

func (s *messageStore) resetMessageLoop(ctx context.Context, account, conversation, stopID string, admit func() error) (bool, error) {
	if !oasetup.AgentHex(conversation, 32) || !oasetup.AgentHex(stopID, 24) {
		return false, nil
	}
	reset := false
	err := s.withMessageLoop(ctx, conversation, func() error {
		row, err := s.readLoopState(ctx, conversation)
		if err != nil || row == nil || row.Conversation.Account != account || row.Stop == nil || row.Stop.StopID != stopID || row.ExpiresAt <= s.now().UnixMilli() {
			return err
		}
		epochs, err := s.loopEpochs(ctx, row.Conversation)
		if err != nil || messageLoopEpochChanged(row.Epochs, epochs) {
			return err
		}
		if err = s.recoverMessageLoop(ctx, row); err != nil {
			return err
		}
		if row.Stop == nil || row.Stop.StopID != stopID {
			return nil
		}
		if err = admit(); err != nil {
			return err
		}
		row.messageLoopProgress, row.Stop = messageLoopProgress{}, nil
		err = s.writeLoopState(ctx, conversation, row)
		reset = err == nil
		return err
	})
	if reset {
		s.advance()
	}
	return reset, err
}

func (s *messageStore) forMessageLoops(ctx context.Context, visit func(string, *messageLoopState) error) error {
	entries, err := os.Open(s.loopStopDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer entries.Close()
	var transient error
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		batch, readErr := entries.ReadDir(64)
		for _, entry := range batch {
			if entry.IsDir() {
				continue
			}
			key, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !oasetup.AgentHex(key, 32) {
				continue
			}
			row, err := s.readLoopState(ctx, key)
			if errors.Is(err, errMessageLoopInvalid) {
				continue
			}
			if err == nil && row == nil {
				err = s.withMessageLoop(ctx, key, func() error {
					row, err := s.readLoopState(ctx, key)
					if err == nil && row == nil {
						_ = removeExpiredLoopFile(ctx, s.loopStopPath(key))
					}
					return err
				})
			}
			if err == nil && row != nil {
				err = visit(key, row)
			}
			if err != nil && transient == nil {
				transient = err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return transient
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (s *messageStore) messageLoopStops(ctx context.Context) ([]messageLoopStop, error) {
	stops := []messageLoopStop{}
	err := s.forMessageLoops(ctx, func(_ string, row *messageLoopState) error {
		if row.Stop == nil || row.ExpiresAt <= s.now().UnixMilli() {
			return nil
		}
		if err := s.recoverMessageLoop(ctx, row); err != nil || row.Stop == nil {
			return err
		}
		epochs, err := s.loopEpochs(ctx, row.Conversation)
		if err != nil {
			return err
		}
		if !messageLoopEpochChanged(row.Epochs, epochs) {
			stops = append(stops, *row.Stop)
		}
		return nil
	})
	sort.Slice(stops, func(i, j int) bool { return stops[i].StoppedAt > stops[j].StoppedAt })
	return stops, err
}
