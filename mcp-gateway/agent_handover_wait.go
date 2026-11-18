package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A tool call that reaches a helper whose image Setup moved aside waits for
// the handover by the call's own deadline, then the successor answers it
// (owner rule 2026-12-04: open chats reconnect by themselves after an update).
// The call's arrival is itself a reason to try the handover again. A failed
// attempt waits for the next native change of the published connector, its
// enrollment or the runtime.

type agentStdioKey struct{}

// withAgentStdio marks ctx as serving the host connection s relays. The
// moved-image route reads it from each request context.
func withAgentStdio(ctx context.Context, s *agentStdio) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, agentStdioKey{}, s)
}

func agentStdioFrom(ctx context.Context) *agentStdio {
	s, _ := ctx.Value(agentStdioKey{}).(*agentStdio)
	return s
}

// changed is closed by the next noteChange.
func (s *agentStdio) changed() <-chan struct{} {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if s.change == nil {
		s.change = make(chan struct{})
	}
	return s.change
}

// noteChange wakes every call waiting for the successor.
func (s *agentStdio) noteChange() {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if s.change != nil {
		close(s.change)
		s.change = nil
	}
}

// awaitSuccessor returns nil once a successor serves the host. It returns an
// errAgentHandoverRefused error when no handover can succeed for this
// connection, and ctx's error when the caller's deadline ends first.
func (s *agentStdio) awaitSuccessor(ctx context.Context) error {
	if s == nil || s.launch == nil {
		return fmt.Errorf("%w: this connector has no successor", errAgentHandoverRefused)
	}
	// A failed attempt is tried again after the next native change of the
	// publication, enrollment or runtime. An attempt that found the previous
	// candidate still exiting is also tried again at its exit.
	for {
		change := s.changed()
		var retired <-chan struct{}
		if s.handedOver() {
			return nil
		}
		s.recMu.Lock()
		fenced, parked := s.fenced, len(s.parked) != 0
		s.recMu.Unlock()
		if fenced || parked {
			return fmt.Errorf("%w for this connection", errAgentHandoverRefused)
		}
		if !s.switching.Load() {
			err := s.handOver(ctx)
			switch {
			case err == nil:
				if s.handedOver() {
					return nil
				}
			case errors.Is(err, errAgentHandoverRefused):
				return err
			case errors.Is(err, errAgentRetirementPending):
				retired = s.retirement()
			case errors.Is(err, errAgentPublicationPending) || ctx.Err() != nil:
			default:
				//unchecked: diagnostic for a failed handover; stderr has no fallback destination
				fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %v\n", os.Getpid(), err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-change:
		case <-retired:
		}
	}
}

// serveMoved answers one tool call of params through the successor once the
// handover completes. It reports false when the handover cannot succeed, and
// the caller names the restart.
func (s *agentStdio) serveMoved(ctx context.Context, params json.RawMessage) (*mcp.CallToolResult, bool) {
	if err := s.awaitSuccessor(ctx); err != nil {
		if errors.Is(err, errAgentHandoverRefused) {
			return nil, false
		}
		return movedImageAnswer(agentHandoverSentence), true
	}
	// The switch marks only the Sends the local server ran. A Send the old
	// helper may have accepted stays unknown, and this one is not sent again.
	if s.uncertainSend(params) {
		return agentUncertainSendResult(), true
	}
	answer, err := s.forwardCall(ctx, params)
	if errors.Is(err, errAgentForwardEnded) {
		// The successor may have done what it received.
		if s.keepSendUncertain(params) {
			return agentUncertainSendResult(), true
		}
		return movedImageAnswer(agentForwardEndedSentence), true
	}
	if err != nil {
		if ctx.Err() != nil {
			return movedImageAnswer(agentHandoverSentence), true
		}
		return movedImageAnswer(fmt.Sprintf("%s: %v", agentSuccessorLost, err)), true
	}
	if len(answer.Error) != 0 && string(answer.Error) != "null" {
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(answer.Error, &failure)
		return movedImageAnswer(failure.Message), true
	}
	var result mcp.CallToolResult
	if err := json.Unmarshal(answer.Result, &result); err != nil {
		return movedImageAnswer(fmt.Sprintf("%s: %v", agentSuccessorLost, err)), true
	}
	return &result, true
}

// forwardCall passes one tools/call to the successor under a replay id and
// returns its answer. Notifications the successor sends for the call carry
// the host's own progress token and reach the host directly.
func (s *agentStdio) forwardCall(ctx context.Context, params json.RawMessage) (agentRPC, error) {
	id := fmt.Sprintf("%scall-%d", agentHandoverID, s.forwardSeq.Add(1))
	rawID, err := json.Marshal(id)
	if err != nil {
		return agentRPC{}, err
	}
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": params})
	if err != nil {
		return agentRPC{}, err
	}
	key := agentRequestKey(rawID)
	reply := make(chan agentRPC, 1)
	s.recMu.Lock()
	if s.forwards == nil {
		s.forwards = make(map[string]chan agentRPC)
	}
	s.forwards[key] = reply
	s.recMu.Unlock()
	defer func() {
		s.recMu.Lock()
		delete(s.forwards, key)
		s.recMu.Unlock()
	}()
	if err := s.writeSuccessor(append(line, '\n')); err != nil {
		return agentRPC{}, err
	}
	select {
	case answer := <-reply:
		return answer, nil
	case <-s.ended:
		return agentRPC{}, errAgentForwardEnded
	case <-ctx.Done():
		cancel, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id}})
		if err == nil {
			_ = s.writeSuccessor(append(cancel, '\n'))
		}
		return agentRPC{}, ctx.Err()
	}
}

// errAgentForwardEnded is a forwarded call whose successor ended after it
// received the call and before it answered.
var errAgentForwardEnded = errors.New("the updated connector ended before it answered")

// agentForwardEndedSentence answers a call whose successor ended after it
// received the call.
const agentForwardEndedSentence = "OpenAbstractions' updated connector ended after it received this request; its outcome is not known."

// keepSendUncertain marks a Send of params uncertain and reports whether
// params is a Send.
func (s *agentStdio) keepSendUncertain(params json.RawMessage) bool {
	var call agentCallParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesSend {
		return false
	}
	if identity := agentSendIdentity(call.Arguments); identity != "" {
		s.recMu.Lock()
		s.uncertain[identity] = true
		s.recMu.Unlock()
	}
	return true
}

func (s *agentStdio) writeSuccessor(line []byte) error {
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.successor == nil {
		return errors.New("no successor serves this connection")
	}
	_, err := s.successor.Write(line)
	return err
}

// forwardAnswer delivers a successor line answering a forwarded call and
// reports whether it was one.
func (s *agentStdio) forwardAnswer(line []byte) bool {
	var message agentRPC
	if json.Unmarshal(line, &message) != nil || message.Method != "" {
		return false
	}
	key := agentRequestKey(message.ID)
	s.recMu.Lock()
	reply, ok := s.forwards[key]
	s.recMu.Unlock()
	if ok {
		select {
		case reply <- message:
		default:
		}
	}
	return ok
}

// agentUncertainSendResult answers the retry of a Send the old helper left
// uncertain; the successor cannot reconcile it.
func agentUncertainSendResult() *mcp.CallToolResult {
	out := wire.EncodeSendResult(&wire.SendResult{Outcome: wire.OutcomeUnknown, Reason: "reconnected"})
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(out)}, &mcp.TextContent{Text: agentHandoverSendSentence, Annotations: &mcp.Annotations{Audience: []mcp.Role{"assistant"}}}},
		StructuredContent: json.RawMessage(out),
	}
}

// movedPictureResume is the follow-up call for a picture or video whose job
// read was refused because Setup moved this helper's image during the call.
// The job keeps running; the successor follows it by its handle. nil for any
// other answer.
func movedPictureResume(request mcp.Request, result mcp.Result) json.RawMessage {
	call, ok := request.(*mcp.CallToolRequest)
	tool, isTool := result.(*mcp.CallToolResult)
	if !ok || !isTool || call.Params == nil || tool.StructuredContent == nil ||
		call.Params.Name != gateway.ToolImageGenerate && call.Params.Name != gateway.ToolVideoGenerate {
		return nil
	}
	raw, err := json.Marshal(tool.StructuredContent)
	var out struct {
		Outcome string `json:"outcome"`
		Handle  string `json:"handle"`
	}
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Outcome != "forbidden" || out.Handle == "" {
		return nil
	}
	params, err := json.Marshal(struct {
		Meta      mcp.Meta       `json:"_meta,omitempty"`
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}{call.Params.Meta, call.Params.Name, map[string]any{"handle": out.Handle}})
	if err != nil {
		return nil
	}
	return params
}
