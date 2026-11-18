package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// chaosApplication is the agent program the chaos helpers serve: a neutral
// plug whose chats are its tool calls' threads.
const chaosApplication = "example-integration"

// chaosHost is the plug's agent program: a call's "threadId" metadata names
// its chat, and each turn it starts is recorded in the queue.
type chaosHost struct {
	queue   *chaosQueue
	runtime *chaosRuntime
}

func (h chaosHost) ChatOf(_ context.Context, meta []byte) (wire.ChatBinding, error) {
	var m struct {
		Thread string `json:"threadId"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Thread == "" {
		return wire.ChatBinding{}, errors.New("the call names no thread")
	}
	return wire.ChatBinding{ChatID: m.Thread}, nil
}

func (h chaosHost) StartsOpenTurns() bool { return true }

func (h chaosHost) LimitsHostTools() bool {
	h.runtime.mu.Lock()
	defer h.runtime.mu.Unlock()
	return !h.runtime.hostToolsOpen
}

func (h chaosHost) StartTurn(_ context.Context, _, pointer, chat string, _ WakeIssued) (bool, error) {
	q := h.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	q.attempts++
	if q.tickets == nil {
		q.tickets = map[string]string{}
	}
	q.tickets[chat] = wakeTicketInPrompt(pointer)
	if q.fail > 0 {
		q.fail--
		return false, errors.New("turn start failed")
	}
	if q.threads == nil {
		q.threads = map[string]int{}
	}
	q.threads[chat]++
	h.runtime.mu.Lock()
	q.revisions = append(q.revisions, strconv.Itoa(h.runtime.revision))
	h.runtime.mu.Unlock()
	return true, nil
}

// hostChaosApplication serves application as the plug of host for the test.
func hostChaosApplication(t *testing.T, application string, host HostChat) {
	t.Helper()
	previous := hosted.Load()
	hosted.Store(&hostedAgent{application: application, agent: agentValue{serve: hostChatServe(host), personTurn: true}})
	t.Cleanup(func() { hosted.Store(previous) })
}

func (chaosHost) ChatLifecycle() bool { return true }
