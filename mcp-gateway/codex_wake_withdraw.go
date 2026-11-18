package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
)

// A Codex chat holds at most one OA wake in its host queue. The connector
// removes queued wakes through the app-server's thread/queue/list and
// thread/queue/delete: before it queues a new wake, and after the chat reads
// its inbox. Codex keeps a thread's queue in its home, so a separate
// app-server process sees and changes the queue Desktop shows.

// codexWakeWithdrawBudget bounds one withdrawal inside its caller's budget.
const codexWakeWithdrawBudget = 4 * time.Second

// codexQueuePages bounds the listing; Codex keeps at most 100 items a thread.
const codexQueuePages = 4

var errCodexHostQueueUnavailable = errors.New("Codex host queue unavailable")

// codexHostQueue reaches one thread's queued inputs through the app-server
// of the Codex CLI the connection currently holds.
type codexHostQueue struct {
	thread string
	start  func(program, directory string) codexAppServerRun

	mu                 sync.Mutex
	program, directory string
}

func newCodexHostQueue(thread string) *codexHostQueue {
	return &codexHostQueue{thread: thread, start: codexAppServerProcess}
}

// use names the held CLI and its folder until the returned release runs.
func (q *codexHostQueue) use(program, directory string) func() {
	q.mu.Lock()
	q.program, q.directory = program, directory
	q.mu.Unlock()
	return func() {
		q.mu.Lock()
		if q.program == program && q.directory == directory {
			q.program, q.directory = "", ""
		}
		q.mu.Unlock()
	}
}

// codexAppServerProcess runs the CLI's stdio app-server in directory.
func codexAppServerProcess(program, directory string) codexAppServerRun {
	return func(ctx context.Context, input *os.File, out io.Writer) error {
		command := childproc.Hidden(exec.CommandContext(ctx, program, "app-server"))
		command.Dir = directory
		command.Stdin = input
		command.Stdout = out
		command.WaitDelay = time.Second
		return command.Run()
	}
}

// codexQueuedWake reports whether a queued input is an OA wake pointer and
// returns its ticket; the fixed pointer without a ticket has an empty one.
func codexQueuedWake(input []json.RawMessage) (string, bool) {
	if len(input) != 1 {
		return "", false
	}
	var item struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(input[0], &item) != nil || item.Type != "text" {
		return "", false
	}
	if item.Text == messagesHookPointer {
		return "", true
	}
	const prefix = "Check your OA inbox with oa_messages_wait (wake_ticket: "
	rest, ok := strings.CutPrefix(item.Text, prefix)
	if !ok || len(rest) < 8 {
		return "", false
	}
	ticket := rest[:8]
	if !validCodexWakeTicket(ticket) || item.Text != codexQueuedWakePrompt(ticket) && item.Text != codexQueuedWakePromptBefore081(ticket) {
		return "", false
	}
	return ticket, true
}

// withdraw deletes every OA wake queued in the thread except those keep
// names, and returns the tickets the host deleted. Other queued inputs stay.
func (q *codexHostQueue) withdraw(ctx context.Context, keep func(string) bool) ([]string, error) {
	if q == nil {
		return nil, errCodexHostQueueUnavailable
	}
	q.mu.Lock()
	program, directory := q.program, q.directory
	q.mu.Unlock()
	if program == "" || q.start == nil || !codexQueueThread.MatchString(q.thread) {
		return nil, errCodexHostQueueUnavailable
	}
	call, cancel := context.WithTimeout(ctx, codexWakeWithdrawBudget)
	defer cancel()
	var deleted []string
	err := codexAppServerSession(call, q.start(program, directory), true, errCodexHostQueueUnavailable, func(rpc codexAppServerCall) error {
		type queued struct {
			id, ticket string
		}
		var wakes []queued
		cursor := ""
		for page := 0; page < codexQueuePages; page++ {
			params := map[string]any{"threadId": q.thread, "limit": 100}
			if cursor != "" {
				params["cursor"] = cursor
			}
			raw, err := rpc("thread/queue/list", params)
			if err != nil {
				return err
			}
			var listing struct {
				Data []struct {
					ID    string            `json:"id"`
					Input []json.RawMessage `json:"input"`
				} `json:"data"`
				NextCursor *string `json:"nextCursor"`
			}
			if json.Unmarshal(raw, &listing) != nil {
				return errCodexHostQueueUnavailable
			}
			for _, item := range listing.Data {
				if ticket, ok := codexQueuedWake(item.Input); ok && item.ID != "" && !keep(ticket) {
					wakes = append(wakes, queued{item.ID, ticket})
				}
			}
			if listing.NextCursor == nil || *listing.NextCursor == "" {
				break
			}
			cursor = *listing.NextCursor
		}
		for _, wake := range wakes {
			raw, err := rpc("thread/queue/delete", map[string]any{"threadId": q.thread, "queuedSubmissionId": wake.id})
			if err != nil {
				return err
			}
			var answer struct {
				Deleted bool `json:"deleted"`
			}
			if json.Unmarshal(raw, &answer) == nil && answer.Deleted {
				deleted = append(deleted, wake.ticket)
			}
		}
		return nil
	})
	return deleted, err
}

// withdrawQueuedWakes removes queued OA wakes before a new one is queued,
// keeping only ticket. A failure is logged and the new wake still goes.
func withdrawQueuedWakes(ctx context.Context, q *codexHostQueue, ticket string) {
	if q == nil {
		return
	}
	deleted, err := q.withdraw(ctx, func(t string) bool { return t != "" && t == ticket })
	if err != nil {
		fmt.Fprintf(messagesCauseLog, "OA_CODEX_RECEIVING wake_withdraw_unavailable thread=%s\n", q.thread)
		return
	}
	if len(deleted) != 0 {
		fmt.Fprintf(messagesCauseLog, "OA_CODEX_RECEIVING wake_replaced thread=%s withdrawn=%d\n", q.thread, len(deleted))
	}
}

// withdrawReadWakes runs after the chat read its inbox while the wake held
// at read start was still unconsumed. The read covered every message that
// wake and older ones were for, so they leave the host queue. A wake reserved
// during the read stays. When the host deleted the held wake, its ledger slot
// clears and the high-water mark moves to readWake, the newest incoming key
// the read covered, so the next new message queues a fresh wake.
func (b *messagesBackend) withdrawReadWakes(ctx context.Context, heldAtRead, readWake string) {
	b.chatMu.Lock()
	q, pending, release := b.hostQueue, b.wakePending, b.wakeWithdrawn
	b.chatMu.Unlock()
	if q == nil || pending == nil || release == nil || heldAtRead == "" {
		return
	}
	reserved, err := pending(ctx)
	if err != nil {
		return
	}
	deleted, err := q.withdraw(ctx, func(t string) bool { return t != "" && t == reserved && t != heldAtRead })
	if err != nil {
		fmt.Fprintf(messagesCauseLog, "OA_CODEX_RECEIVING wake_withdraw_unavailable thread=%s\n", q.thread)
		return
	}
	for _, ticket := range deleted {
		if ticket != heldAtRead {
			continue
		}
		if released, err := release(ctx, heldAtRead, readWake); err == nil && released {
			b.publishWakeConfirmed(ctx)
		}
	}
	if len(deleted) != 0 {
		fmt.Fprintf(messagesCauseLog, "OA_CODEX_RECEIVING wake_withdrawn_after_read thread=%s withdrawn=%d\n", q.thread, len(deleted))
	}
}
