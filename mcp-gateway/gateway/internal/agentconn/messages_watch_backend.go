package agentconn

import (
	"context"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// MessagesWatch is the chat's own headers observation. A plain observation
// also carries the action approval this chat is told of; turn signals,
// health claims and wake reservations stay Messages-only.
func (b *messagesBackend) MessagesWatch(ctx context.Context, in gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error) {
	if in.ReserveApproval != "" {
		return b.reserveApprovalWake(ctx, in)
	}
	if longWatch(in) {
		if receiver, ok := b.chatBodyBackend(ctx); ok && receiver != b && b.headerSessions != nil {
			return b.watchParked(ctx, receiver, in), nil
		}
		in.WaitMs = headersLegacyWaitMs
	}
	out, err := b.messagesWatch(ctx, in)
	if err == nil && out.Outcome.String() == "page" {
		if in.Turn == "" && in.Health == "" && in.ReserveWake == "" {
			b.readApprovalWake(ctx, &out.WatchMetadata)
		}
		if out.Reason == "" {
			// Publish the live mark after the watch's last blocking
			// observation. Its approval must match this response. A prompt-id
			// question asks about that step's prompt, not the old turn mark.
			turn := b.turnBackend()
			if in.PromptID != "" {
				out.PeerFullTools, out.ReplyOnlySender, out.ReplyOnlyReason = turn.promptLimit(ctx, in.PromptID)
			} else {
				out.PeerFullTools, out.ReplyOnlySender = turn.peerFullTools(ctx, true)
			}
		}
	}
	return out, err
}
