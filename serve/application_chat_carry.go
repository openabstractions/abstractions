package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
)

// errChatCarryUnlinked stops a move of an app's name while no message store
// can carry its chats.
var errChatCarryUnlinked = errors.New("applications: the message store is not linked; the app's chats cannot move with its name yet")

// carryMovedChatsLocked carries the chats of the program a registration
// continues to the registering program, before the registration is written.
// It runs only for a registration the registry proved continues the entry:
// moved, or the installed image that took over a legacy entry's name. A
// carry that cannot finish stops the registration with one log line, and the
// app stays on its former program until the next pass.
func (d *applicationDirectory) carryMovedChatsLocked(ctx context.Context, name string, moved, exists bool, source string, f applicationV3ManifestFile) error {
	from := ""
	switch {
	case moved:
		from = d.v3.files[name].Source.Program
	case !exists && source == "self":
		if e, ok := legacyEnrollmentFor(ctx, name, f.Source.Program); ok {
			from = e.mark.Program
		}
	}
	if from == "" || oasetup.SamePrograms(from, f.Source.Program) {
		return nil
	}
	return d.carryChatsFor(ctx, name, from, f.Source.Program)
}

// carryChatsFor runs the linked chat carry for app name in the directory's
// account, logging the cause when it cannot.
func (d *applicationDirectory) carryChatsFor(ctx context.Context, name, from, to string) error {
	err := errChatCarryUnlinked
	if d.chatCarry != nil {
		err = d.chatCarry(ctx, d.owner, from, to)
	}
	if err != nil {
		log.Printf("applications: %s stays on its former program until its chats move: %v", name, err)
	}
	return err
}
