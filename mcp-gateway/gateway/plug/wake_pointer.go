package plug

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"regexp"
	"strings"
	"sync"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/catalogue"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// wakeTicketOf returns the ticket of text when the whole of text has the
// form of a wake pointer OpenAbstractions writes, in this release's forms or
// in the forms earlier releases queued. A form without a ticket gives none:
// only a ticket can show that a text is ours.
func wakeTicketOf(text string) (string, bool) {
	for _, form := range append(wakeForms(), earlierWakeForms...) {
		if match := form.FindStringSubmatch(text); match != nil && len(match) == 2 {
			return match[1], true
		}
	}
	return "", false
}

// earlierWakeForms are the whole texts earlier releases queued into a chat,
// with the ticket as one word of letters, digits, '-' or '_'.
var earlierWakeForms = []*regexp.Regexp{
	regexp.MustCompile(`^Check your OA inbox with oa_messages_(?:read|wait) \(wake_ticket: ([A-Za-z0-9_-]+)\)\. This turn is reply-only unless the person allowed more: read the message, read files to answer and reply with oa_messages_reply\.$`),
	regexp.MustCompile(`^Check your OA inbox with oa_messages_wait \(wake_ticket: ([A-Za-z0-9_-]+)\)\.$`),
}

// removeQueuedWakes removes the wakes host's program holds queued for chat,
// keeping pointer, the new turn's own, and every other text. A queued text
// is a wake only when it has a wake's form and issued knows its ticket for
// this chat; a ticket that cannot be checked now keeps its text. A failure
// writes one log line; the turn still starts.
func removeQueuedWakes(ctx context.Context, host Host, chat, pointer string, issued agentconn.WakeIssued) {
	queued, ok := host.(HostQueuedTurns)
	if !ok || chat == "" || issued == nil {
		return
	}
	var unchecked error
	removed, err := hostCall(ctx, "RemoveQueuedTurns", func(ctx context.Context) (int, error) {
		return queued.RemoveQueuedTurns(ctx, chat, func(text string) bool {
			if text == pointer {
				return false
			}
			ticket, ok := wakeTicketOf(text)
			if !ok {
				return false
			}
			known, err := issued(ctx, ticket)
			if err != nil {
				unchecked = err
				return false
			}
			return known
		})
	})
	if unchecked != nil {
		slog.WarnContext(ctx, "agent plug: wakes whose ticket could not be checked stay queued", "chat", chat, "error", unchecked.Error())
	}
	switch {
	case err != nil:
		slog.WarnContext(ctx, "agent plug: earlier wakes stay queued", "chat", chat, "error", err.Error())
	case removed != 0:
		slog.InfoContext(ctx, "agent plug: earlier queued wakes removed", "chat", chat, "count", removed)
	}
}

// wakeForms are the templates of catalogue.WakePrompt as whole-text patterns:
// the ticket is the one captured group and every other field matches its
// value's form (wakeFieldForm). An unreadable catalogue gives no forms and
// one log line.
// wakeFieldForm is the pattern of one quoted template field other than the
// ticket: a count is digits, and a sender is any text without a line break.
func wakeFieldForm(quoted string) string {
	switch strings.Trim(quoted, `\{}`) {
	case "unread", "pending_questions", "answerable_asks", "waiting_asks", "awaited_replies":
		return `[0-9]+`
	}
	return `[^\r\n]+`
}

var wakeForms = sync.OnceValue(func() []*regexp.Regexp {
	templates, err := catalogue.WakePrompt()
	var all map[string]any
	if err == nil {
		raw, marshalErr := json.Marshal(templates)
		err = errors.Join(marshalErr, json.Unmarshal(raw, &all))
	}
	if err != nil {
		log.Printf("agent plug: wake templates unreadable (%v)", err)
		return nil
	}
	var forms []*regexp.Regexp
	var collect func(v any)
	collect = func(v any) {
		switch v := v.(type) {
		case string:
			pattern := regexp.QuoteMeta(v)
			pattern = strings.Replace(pattern, regexp.QuoteMeta("{ticket}"), `([A-Za-z0-9_-]+)`, 1)
			pattern = strings.ReplaceAll(pattern, regexp.QuoteMeta("{ticket}"), `[A-Za-z0-9_-]+`)
			pattern = regexp.MustCompile(`\\\{[a-z_]+\\\}`).ReplaceAllStringFunc(pattern, wakeFieldForm)
			forms = append(forms, regexp.MustCompile(`^`+pattern+`$`))
		case map[string]any:
			for _, inner := range v {
				collect(inner)
			}
		}
	}
	collect(all)
	return forms
})
