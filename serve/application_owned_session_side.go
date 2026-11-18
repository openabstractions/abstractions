package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/openabstractions/abstraction-identity/listen"
)

// sideCallPrefix starts the request id of every side call.
const sideCallPrefix = "oa-side-"

// writeFrame writes one whole frame to the application, ordered with every
// other frame write of the session.
func (s *ownedApplicationSession) writeFrame(frame []byte) error {
	s.frameMu.Lock()
	defer s.frameMu.Unlock()
	return listen.WriteFrameTo(s.in, frame, ownedApplicationFrameLimit)
}

// sideCall sends one tools/call beside the turn: it takes no turn, waits
// for no other call, and ordinary calls go on while it waits. Its answer
// comes to it by its own request id. The runtime uses it only for a call
// the application's kept manifest says it answers beside its other calls.
// When ctx ends first, the call sends notifications/cancelled for its id
// and a late answer is dropped. A session that ends answers it with the
// session's error. authorize runs before the write.
func (s *ownedApplicationSession) sideCall(ctx context.Context, tool string, arguments []byte, authorize func(context.Context) error) ([]byte, error) {
	select {
	case <-s.initialized:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, s.closedError()
	}
	if err := authorize(ctx); err != nil {
		return nil, err
	}
	name, _ := json.Marshal(tool)
	params := append([]byte(`{"name":`), name...)
	params = append(params, `,"arguments":`...)
	params = append(params, arguments...)
	if s.protocol == "2026-07-28" {
		meta, _ := json.Marshal(ownedApplicationMeta(s.protocol))
		params = append(params, `,"_meta":`...)
		params = append(params, meta...)
	}
	params = append(params, '}')
	answer := make(chan ownedApplicationMessage, 1)
	s.sideMu.Lock()
	s.sideNext++
	id := fmt.Sprintf("%s%d", sideCallPrefix, s.sideNext)
	if s.side == nil {
		s.side = map[string]chan ownedApplicationMessage{}
	}
	s.side[id] = answer
	s.sideMu.Unlock()
	drop := func() {
		s.sideMu.Lock()
		delete(s.side, id)
		s.sideMu.Unlock()
	}
	idJSON, _ := json.Marshal(id)
	frame := append([]byte(`{"jsonrpc":"2.0","id":`), idJSON...)
	frame = append(frame, `,"method":"tools/call","params":`...)
	frame = append(frame, params...)
	frame = append(frame, '}')
	if len(frame) > ownedApplicationFrameLimit {
		drop()
		return nil, errors.New("application host: oversized side call")
	}
	written := make(chan error, 1)
	go func() { written <- s.writeFrame(frame) }()
	cancel := func() {
		drop()
		// The cancel follows the call's own frame, after its write.
		go func() {
			if <-written != nil {
				return
			}
			note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id}})
			select {
			case <-s.done:
			default:
				_ = s.writeFrame(note)
			}
		}()
	}
	select {
	case err := <-written:
		if err != nil {
			drop()
			return nil, err
		}
		written <- nil
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-s.done:
		drop()
		return nil, s.closedError()
	}
	var message ownedApplicationMessage
	select {
	case message = <-answer:
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-s.done:
		drop()
		return nil, s.closedError()
	}
	var reply struct {
		Result *struct {
			Structured json.RawMessage `json:"structuredContent"`
			Content    []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(message.frame, &reply); err != nil {
		return nil, err
	}
	if reply.Result == nil {
		return nil, fmt.Errorf("application host: %s answered an error", tool)
	}
	if len(reply.Result.Structured) == 0 || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
		return nil, errors.Join(errOwnedApplicationUncertain, &ownedApplicationInvalidAnswer{cause: errors.New("malformed")})
	}
	canonical := []byte(reply.Result.Content[0].Text)
	if err := ownedApplicationJSON(canonical); err != nil {
		return nil, errors.Join(errOwnedApplicationUncertain, &ownedApplicationInvalidAnswer{cause: err})
	}
	return bytes.Clone(canonical), nil
}

// answerSide hands a frame whose id is a side call's to that call's waiter
// and reports true. A side call's id nobody waits for any more is dropped
// with one log line, and so is a request that carries a side call's id,
// whose call keeps waiting. Every other frame reports false and goes to the
// turn holder.
func (s *ownedApplicationSession) answerSide(frame []byte) bool {
	var reply struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(frame, &reply) != nil || len(reply.ID) == 0 {
		return false
	}
	var id string
	if json.Unmarshal(reply.ID, &id) != nil || !strings.HasPrefix(id, sideCallPrefix) {
		return false
	}
	if reply.Method != "" {
		// A request is no answer: the side call keeps waiting for its own.
		log.Printf("application host: %s dropped a request that carries side call id %s", s.bindingValue().application, id)
		return true
	}
	s.sideMu.Lock()
	answer := s.side[id]
	delete(s.side, id)
	s.sideMu.Unlock()
	if answer == nil {
		log.Printf("application host: %s dropped an answer to side call %s nobody waits for", s.bindingValue().application, id)
		return true
	}
	answer <- ownedApplicationMessage{frame: bytes.Clone(frame)}
	return true
}
