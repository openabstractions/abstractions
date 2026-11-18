package agentconn

import (
	"context"
	"crypto/rand"
	"errors"
)

// ErrWakeIssued answers HostWakePointer for a wake key that already has its
// ticket: the turn that ticket started is that wake's turn.
var ErrWakeIssued = errWakeAlreadyIssued

// HostWakePointer issues a ticket for wake in the wake tickets of a plug's
// chat, the ones the chat's own connection in state confirms a read from,
// and returns the pointer text that carries it: the first prompt of the turn
// the wake starts. inbox is the chat's mailbox and chat the chat's ID in its
// agent program. The woken turn reads with that ticket, so the chat's
// connection confirms the wake and states it to the runtime.
func HostWakePointer(ctx context.Context, application, state, inbox, chat, wake string) (string, error) {
	if wake == "" || !validMessageWake(wake) {
		return "", errors.New("agent plug: wake key unavailable")
	}
	var text string
	err := hostWakeTickets(ctx, application, state, inbox, chat, func(tickets *wakeTicketState) error {
		ticket, err := tickets.Reserve(ctx, wake)
		if err != nil {
			return err
		}
		text, err = tickets.Pointer(ctx, ticket, "")
		return err
	})
	return text, err
}

// HostWakeWithdraw removes the unread ticket HostWakePointer issued for wake
// when the plug could not start its turn. The next wake with that key then
// issues a new ticket and starts a turn.
func HostWakeWithdraw(ctx context.Context, application, state, inbox, chat, wake string) error {
	return hostWakeTickets(ctx, application, state, inbox, chat, func(tickets *wakeTicketState) error {
		return tickets.Withdraw(ctx, wake)
	})
}

// HostWakeIssued reports whether ticket is one HostWakePointer or the open
// chat's wake put in a pointer for chat. The tickets live in state, so a
// restarted helper still knows them; a ticket another helper's book issued
// is unknown.
func HostWakeIssued(ctx context.Context, application, state, inbox, chat, ticket string) (bool, error) {
	var known bool
	err := hostWakeTickets(ctx, application, state, inbox, chat, func(tickets *wakeTicketState) error {
		var err error
		known, err = tickets.Pointed(ctx, ticket)
		return err
	})
	return known, err
}

// hostWakeTickets opens the wake tickets of a plug's chat in state for use.
func hostWakeTickets(ctx context.Context, application, state, inbox, chat string, use func(*wakeTicketState) error) error {
	root, _, err := setupIdentity(ctx, state, true)
	if err != nil {
		return err
	}
	defer root.Close()
	tickets, err := newWakeReceiptAt(root, application, inbox, chat, rand.Reader, false)
	if err != nil {
		return err
	}
	return use(tickets)
}
