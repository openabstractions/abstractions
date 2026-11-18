package agentconn

import (
	"context"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
)

// Host claims are diagnostic metadata. They never participate in admission,
// routing, inbox ownership, permission, readiness or lease decisions.
func messagesWatchHealthStatus(base, claim string) string {
	text := diagnostic.WatchHealthText(claim)
	if text == "" {
		return base
	}
	return messagesStatusSuffix(base, text)
}

// messagesStatusSuffix appends one " | text" part within the 200-rune
// status bound, shortening the base first.
func messagesStatusSuffix(base, text string) string {
	if base == "" {
		return text
	}
	suffix := " | " + text
	runes := []rune(base)
	if limit := 200 - len([]rune(suffix)); len(runes) > limit {
		runes = runes[:max(limit, 0)]
	}
	return string(runes) + suffix
}

// Only normal scheduled status upkeep projects a claim. Recording one does
// not call InboxOpen, Announce, or signal any renewal/readiness owner.
func (s *messagesInboxStatus) recordWatchHealth(ctx context.Context, claim string) bool {
	if s == nil {
		return false
	}
	// mu is held only around status fields, never across a runtime call.
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	s.watchHealth = claim
	return true
}
