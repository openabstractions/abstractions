package agentconn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// Wake tickets. The runtime
// decides each wake and records it in the chat's record, so a helper keeps no
// high-water mark, held slot, receipt or busy state. What stays is the S5
// proof that a turn was woken: the tickets this helper's pointers carried,
// a few per thread, kept in the helper's state folder so a restarted helper
// still knows them. A ticket's pointer is read once.
type wakeTicketState struct {
	// Reserve issues a new ticket for a wake the runtime offered.
	Reserve func(context.Context, string) (string, error)
	// Pointer is the fixed prompt that carries ticket.
	Pointer func(context.Context, string, string) (string, error)
	// ConfirmChatWake reads the pointer of ticket once, by the current typed
	// chat owner, and returns the wake key it carried. The read takes only a
	// ticket of this mailbox within its lease; TurnWake then refuses a wake
	// key whose message no longer waits, which ends the ticket with its key.
	// An empty ticket reads the newest pointer handed to the adapter, except
	// for a host queue that requires the exact ticket.
	ConfirmChatWake func(context.Context, string) (string, bool, error)
	// Held reports a Codex pointer handed to the host and not yet read
	// within the lease: a read now belongs to the turn it starts.
	Held func(context.Context) (bool, error)
	// Issued reports a Codex ticket this book handed to the host for this
	// thread. A read with it belongs to a turn OA's pointer started.
	Issued func(context.Context, string) (bool, error)
	// Withdraw removes the unread ticket of a wake key whose turn did not
	// start, so the next wake with that key issues a new ticket.
	Withdraw func(context.Context, string) error
}

type wakeTicketBook struct {
	Profile string
	Threads map[string][]wakeTicket
}

// wakeTicket keeps no pointer text: the text is computed from the ticket
// each time, so a changed state file cannot put words in a host's queue.
// Mailbox is a digest of the mailbox context the ticket was issued for.
type wakeTicket struct {
	Ticket, Wake, Binding string
	Mailbox               string `json:",omitempty"`
	Issued                int64
	Pointed               bool `json:",omitempty"`
	Read                  bool `json:",omitempty"`
}

const (
	wakeTicketProfile = "oa-wake-tickets@1"
	// wakeTicketsPerThread and wakeTicketThreads bound the book.
	wakeTicketsPerThread = 4
	wakeTicketThreads    = 64
)

// wakeTicketLease is how long a wake's ticket lives; within it no second
// wake is issued, and it bounds the queue command that delivers a wake.
var wakeTicketLease = 30 * time.Minute

// errWakeAlreadyIssued refuses a second ticket for a wake key: the chat
// already has that wake's pointer.
var errWakeAlreadyIssued = errors.New("wake already issued")

func validCodexWakeTicket(ticket string) bool {
	if len(ticket) != 8 && len(ticket) != 64 {
		return false
	}
	for _, c := range ticket {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return false
			}
		}
	}
	return true
}

// codexQueuedWakePrompt is the pointer OA queues into a Codex thread. It
// tells the turn it is reply-only (S5 ruling, 2026-11-22): OA refuses its
// OA tools outside the list, while Codex's own tools follow Codex's approval
// policy.
func codexQueuedWakePrompt(ticket string) string {
	return queuedWakePromptRead(ticket)
}

// queuedWakePromptWait is the pointer's oa_messages_wait form that
// earlier releases queued; a withdrawal still accepts it.
func queuedWakePromptWait(ticket string) string {
	return "Check your OA inbox with oa_messages_wait (wake_ticket: " + ticket + "). This turn is reply-only unless the person allowed more: read the message, read files to answer and reply with oa_messages_reply."
}

// queuedWakePromptRead is the pointer's oa_messages_read form.
func queuedWakePromptRead(ticket string) string {
	return "Check your OA inbox with oa_messages_read (wake_ticket: " + ticket + "). This turn is reply-only unless the person allowed more: read the message, read files to answer and reply with oa_messages_reply."
}

// codexQueuedWakePromptBefore081 is the pointer earlier releases queued; a
// thread may still hold one.
func codexQueuedWakePromptBefore081(ticket string) string {
	return "Check your OA inbox with oa_messages_wait (wake_ticket: " + ticket + ")."
}

func shortWakeTicket(random io.Reader, retained []string) (string, error) {
	for {
		var nonce [4]byte
		if _, err := io.ReadFull(random, nonce[:]); err != nil {
			return "", err
		}
		ticket := hex.EncodeToString(nonce[:])
		collision := false
		for _, prior := range retained {
			collision = collision || prior == ticket
		}
		if !collision {
			return ticket, nil
		}
	}
}

func validMessageWake(value string) bool {
	if len(value) > 128 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// openTurnWakeReceipt opens the wake tickets of a host that runs turns for
// open chats: the host queues the short pointer and a read needs its exact
// ticket.
func openTurnWakeReceipt(ctx context.Context, application, nativeContext, thread string, clocks ...func() time.Time) (*wakeTicketState, error) {
	if !codexQueueThread.MatchString(thread) {
		return nil, errors.New("open-turn wake binding unavailable")
	}
	return newChatWakeReceipt(ctx, application, nativeContext, thread, rand.Reader, true, clocks...)
}

// useWakeState gives a chat receiver its thread's wake tickets: confirm after
// a body read, the fixed pointer, and a reservation of a new ticket. Every
// agent's chat binding wires it here.
func (b *messagesBackend) useWakeState(state *wakeTicketState) {
	b.wakeConfirm = state.ConfirmChatWake
	b.wakeHeld = state.Held
	b.wakeIssued = state.Issued
	b.wakePointer = state.Pointer
	b.wakeReserve = state.Reserve
}

func chatWakeReceiptWithRandom(ctx context.Context, application, nativeContext, thread string, random io.Reader, clocks ...func() time.Time) (*wakeTicketState, error) {
	return newChatWakeReceipt(ctx, application, nativeContext, thread, random, false, clocks...)
}

func newChatWakeReceipt(ctx context.Context, application, nativeContext, thread string, random io.Reader, codex bool, clocks ...func() time.Time) (*wakeTicketState, error) {
	d := diagnostic.From(ctx)
	if d == nil {
		return nil, errors.New("chat wake binding unavailable: this helper holds no state folder record")
	}
	return newWakeReceiptAt(d.Root(), application, nativeContext, thread, random, codex, clocks...)
}

// newWakeReceiptAt opens the wake tickets in the state folder root. The
// helper passes its own state folder; the runtime's Codex start passes the
// recipe's, the same folder.
func newWakeReceiptAt(root setupIdentityRef, application, nativeContext, thread string, random io.Reader, codex bool, clocks ...func() time.Time) (*wakeTicketState, error) {
	if root == nil {
		return nil, errors.New("chat wake binding unavailable: this helper holds no state folder record")
	}
	if !chatpresence.RoutingContext.MatchString(nativeContext) {
		return nil, errors.New("chat wake binding unavailable: the chat's context is not a routing context")
	}
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	program = identity.NormalizeSubjectProgram(identity.CanonicalProgramPath(program))
	now := time.Now
	if len(clocks) != 0 {
		now = clocks[0]
	}
	sum := sha256.Sum256([]byte(program + "\x00" + application + "\x00" + nativeContext + "\x00" + thread))
	binding := hex.EncodeToString(sum[:])
	threadSum := sha256.Sum256([]byte(nativecli.AgentApplicationBase(application) + "\x00" + thread))
	slot := hex.EncodeToString(threadSum[:])
	mailboxSum := sha256.Sum256([]byte(nativeContext))
	mailbox := hex.EncodeToString(mailboxSum[:])
	path := filepath.Join(root.FileID().Path(), "wake-tickets.json")
	// The helper repairs its own record: an unreadable book starts empty,
	// which only forgets earlier tickets.
	decode := func(raw []byte) wakeTicketBook {
		book := wakeTicketBook{Profile: wakeTicketProfile, Threads: map[string][]wakeTicket{}}
		var kept wakeTicketBook
		if len(raw) != 0 && json.Unmarshal(raw, &kept) == nil && kept.Profile == wakeTicketProfile && kept.Threads != nil && len(kept.Threads) <= wakeTicketThreads {
			book = kept
		}
		// A thread holds at least one ticket; an empty one is no thread.
		for key, rows := range book.Threads {
			if len(rows) == 0 {
				delete(book.Threads, key)
			}
		}
		return book
	}
	current := func(call context.Context) error {
		if !setupIdentitiesCurrent(call, []setupIdentityRef{root}) {
			return errors.New("Codex wake state changed")
		}
		return nil
	}
	read := func(call context.Context) ([]wakeTicket, error) {
		if err := current(call); err != nil {
			return nil, err
		}
		raw, err := cas.ReadLimitContext(call, path, 64<<10)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return decode(raw).Threads[slot], nil
	}
	change := func(call context.Context, edit func([]wakeTicket) []wakeTicket) error {
		if err := current(call); err != nil {
			return err
		}
		err := cas.ChangeLimitContext(call, path, 64<<10, func(raw []byte) ([]byte, error) {
			book := decode(raw)
			tickets := edit(append([]wakeTicket(nil), book.Threads[slot]...))
			if len(tickets) > wakeTicketsPerThread {
				tickets = tickets[len(tickets)-wakeTicketsPerThread:]
			}
			// A read or pointer for a thread without tickets records nothing,
			// and a withdrawal of a thread's last ticket removes the thread.
			if len(tickets) == 0 {
				if _, ok := book.Threads[slot]; !ok {
					return raw, nil
				}
				delete(book.Threads, slot)
				return json.Marshal(book)
			}
			if _, ok := book.Threads[slot]; !ok && len(book.Threads) >= wakeTicketThreads {
				// A full book forgets the thread issued to longest ago.
				oldest, at := "", int64(0)
				for key, rows := range book.Threads {
					if last := rows[len(rows)-1].Issued; oldest == "" || last < at {
						oldest, at = key, last
					}
				}
				delete(book.Threads, oldest)
			}
			book.Threads[slot] = tickets
			return json.Marshal(book)
		})
		if errors.Is(err, cas.ErrNoValue) {
			return nil
		}
		return err
	}
	live := func(t wakeTicket) bool { return now().UnixMilli()-t.Issued < wakeTicketLease.Milliseconds() }
	reserve := func(call context.Context, wake string) (string, error) {
		if wake == "" || !validMessageWake(wake) {
			return "", nil
		}
		ticket, repeated := "", false
		err := change(call, func(rows []wakeTicket) []wakeTicket {
			retained := make([]string, 0, len(rows))
			for i, t := range rows {
				retained = append(retained, t.Ticket)
				if t.Wake != wake || t.Binding != binding {
					continue
				}
				// One wake key gets one ticket, also while the runtime's
				// record of it is still being written. A ticket never
				// handed to the queue was reserved by an attempt that did
				// not start, here or before a restart: it carries the wake.
				if t.Pointed {
					repeated = true
				} else if ticket == "" {
					// The reused ticket's lease starts now, so the turn its
					// pointer starts can read it.
					ticket, rows[i].Issued = t.Ticket, max(0, now().UnixMilli())
				}
			}
			if repeated || ticket != "" {
				return rows
			}
			var e error
			if ticket, e = shortWakeTicket(random, retained); e != nil {
				ticket = ""
				return rows
			}
			return append(rows, wakeTicket{Ticket: ticket, Wake: wake, Binding: binding, Mailbox: mailbox, Issued: max(0, now().UnixMilli())})
		})
		if repeated && err == nil {
			ticket, err = "", errWakeAlreadyIssued
		}
		if ticket == "" && err == nil {
			err = errors.New("Codex wake ticket unavailable")
		}
		return ticket, err
	}
	pointer := func(call context.Context, ticket, sender string) (string, error) {
		found, repeat, claimed := false, false, false
		err := change(call, func(rows []wakeTicket) []wakeTicket {
			for i, t := range rows {
				if t.Ticket == ticket && t.Binding == binding && validCodexWakeTicket(ticket) {
					// A ticket goes to the queue once: a second process that
					// reserved the same ticket gets no pointer.
					claimed = t.Pointed
					rows[i].Pointed, found = true, !t.Pointed
					break
				}
				repeat = repeat || t.Binding == binding
			}
			return rows
		})
		if err == nil && claimed {
			err = errWakeAlreadyIssued
		}
		if err != nil || !found {
			return "", err
		}
		if codex && len(ticket) == 8 {
			return codexQueuedWakePrompt(ticket), nil
		}
		if codex {
			sender = ""
		}
		return messagesTicketPointer(ticket, sender, repeat)
	}
	confirmChat := func(call context.Context, ticket string) (string, bool, error) {
		if !strings.HasPrefix(nativeContext, "chat-") {
			return "", false, nil
		}
		anyHeld := ticket == "" && !codex
		if !anyHeld && !validCodexWakeTicket(ticket) {
			return "", false, nil
		}
		wake, confirmed := "", false
		err := change(call, func(rows []wakeTicket) []wakeTicket {
			for i := len(rows) - 1; i >= 0; i-- {
				t := rows[i]
				if t.Read || !t.Pointed || t.Mailbox != mailbox || !live(t) || !anyHeld && t.Ticket != ticket {
					continue
				}
				rows[i].Read, wake, confirmed = true, t.Wake, true
				break
			}
			return rows
		})
		return wake, confirmed && err == nil, err
	}
	held := func(call context.Context) (bool, error) {
		if !codex {
			return false, nil
		}
		rows, err := read(call)
		if err != nil || len(rows) == 0 {
			return false, err
		}
		t := rows[len(rows)-1]
		return t.Binding == binding && t.Pointed && !t.Read && live(t), nil
	}
	issued := func(call context.Context, ticket string) (bool, error) {
		if !codex || !validCodexWakeTicket(ticket) {
			return false, nil
		}
		rows, err := read(call)
		for _, t := range rows {
			if t.Ticket == ticket && t.Pointed {
				return true, err
			}
		}
		return false, err
	}
	withdraw := func(call context.Context, wake string) error {
		// A queue that did not start within the caller's limit still gives
		// its ticket back: the book edit is local and short.
		return change(context.WithoutCancel(call), func(rows []wakeTicket) []wakeTicket {
			return slices.DeleteFunc(rows, func(t wakeTicket) bool { return t.Wake == wake && t.Binding == binding && !t.Read })
		})
	}
	return &wakeTicketState{Reserve: reserve, Pointer: pointer, ConfirmChatWake: confirmChat, Held: held, Issued: issued, Withdraw: withdraw}, nil
}
