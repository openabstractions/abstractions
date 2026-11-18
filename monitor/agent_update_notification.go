package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
)

// activateAgentUpdateNotification does nothing: a connection update offers no
// Undo, and the runtime withdraws an Undo an earlier release posted.
func activateAgentUpdateNotification(context.Context, asksapi.NotificationRecord, string) error {
	return nil
}
