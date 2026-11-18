package plug

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/catalogue"
)

// Every ticketed wake form the catalogue holds, filled with a ticket and a
// sender of any punctuation, gives its ticket; a form without a ticket and a
// person's text give none.
func TestWakeTicketOfKnowsEveryWakeForm(t *testing.T) {
	templates, err := catalogue.WakePrompt()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(templates)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer("{ticket}", "a1b2c3d4", "{sender}", "Node.js", "{unread}", "2", "{pending_questions}", "1",
		"{answerable_asks}", "1", "{waiting_asks}", "1", "{awaited_replies}", "1")
	var check func(name string, v any)
	check = func(name string, v any) {
		switch v := v.(type) {
		case string:
			ticket, ok := wakeTicketOf(fill.Replace(v))
			if strings.Contains(v, "{ticket}") != (ok && ticket == "a1b2c3d4") {
				t.Errorf("%s: wakeTicketOf(%q) = %q, %v", name, fill.Replace(v), ticket, ok)
			}
		case map[string]any:
			for k, inner := range v {
				check(name+"."+k, inner)
			}
		}
	}
	check("wake_prompt", all)
	for _, text := range []string{
		"OpenAbstractions: another message (look at this yourself).",
		"the person's own next prompt",
		"OpenAbstractions: message from Ann\nand rebase. Read it with oa_messages_read, ticket t1.",
		"",
	} {
		if _, ok := wakeTicketOf(text); ok {
			t.Errorf("%q is taken for a wake pointer", text)
		}
	}
}

// queueHost is a program that keeps queued turns for one chat.
type queueHost struct {
	turnHost
	queue []string
}

func (h *queueHost) RemoveQueuedTurns(_ context.Context, chat string, remove func(string) bool) (int, error) {
	if chat != "thread-1" {
		return 0, ErrNotFound
	}
	n := len(h.queue)
	h.queue = slices.DeleteFunc(h.queue, remove)
	return n - len(h.queue), nil
}

// Before a turn starts the plug removes its own earlier queued wakes, in
// every form, from any sender, when this chat's wakes carried their tickets.
// It keeps the new pointer, a person's text that begins like a wake, a wake
// text someone added a sentence to, and a person's text of a wake's exact
// form whose ticket no wake of this chat carried.
func TestPlugRemovesOnlyItsQueuedWakes(t *testing.T) {
	const tail = " This turn is reply-only unless the person allowed more: read the message, read files to answer and reply with oa_messages_reply."
	pointer := "Check your OA inbox with oa_messages_read (wake_ticket: cccccccc)." + tail
	person := "Check your OA inbox with oa_messages_read and then fix the failing build."
	changed := "Check your OA inbox with oa_messages_wait (wake_ticket: bbbbbbbb). Then summarise the day."
	personForm := "OpenAbstractions: message from Ann. Read it with oa_messages_read, ticket 0badf00d."
	queue := []string{
		"Check your OA inbox with oa_messages_wait (wake_ticket: aaaaaaaa)." + tail,
		person,
		"Check your OA inbox with oa_messages_wait (wake_ticket: dddddddd).",
		"OpenAbstractions: message from Node.js. Read it with oa_messages_read, ticket eeeeeeee.",
		"OpenAbstractions: message from Yahoo!. Read it with oa_messages_read, ticket ffffffff.",
		changed,
		personForm,
		pointer,
	}
	ours := map[string]bool{"aaaaaaaa": true, "bbbbbbbb": true, "cccccccc": true, "dddddddd": true, "eeeeeeee": true, "ffffffff": true}
	issued := func(_ context.Context, ticket string) (bool, error) { return ours[ticket], nil }
	host := &queueHost{queue: slices.Clone(queue)}
	removeQueuedWakes(t.Context(), host, "thread-1", pointer, issued)
	if want := []string{person, changed, personForm, pointer}; !slices.Equal(host.queue, want) {
		t.Fatalf("queue after the wake = %q, want %q", host.queue, want)
	}
	t.Run("a ticket that cannot be checked keeps every text", func(t *testing.T) {
		host := &queueHost{queue: slices.Clone(queue)}
		removeQueuedWakes(t.Context(), host, "thread-1", pointer, func(context.Context, string) (bool, error) {
			return false, errors.New("wake tickets unreadable")
		})
		if !slices.Equal(host.queue, queue) {
			t.Fatalf("queue = %q, want it unchanged", host.queue)
		}
	})
}
