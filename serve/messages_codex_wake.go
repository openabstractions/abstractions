package main

import (
	"context"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// messageWakeKey is the wake key of this message in its receiving chat's
// inbox, as that chat's headers project it. The launcher reserves its pointer
// under this key in the existing wake ledger, one key per new message.
func (h *applicationsHost) messageWakeKey(ctx context.Context, key string, r *messageRecord, request *msg.SendRequest) (string, error) {
	return h.messages.wakeForRecord(ctx, messageStateReceiver(r, request), key, r)
}
