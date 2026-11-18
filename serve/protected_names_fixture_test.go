package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The package's fixtures register helper names from unsigned images in
// temporary folders. Their directories take admitEveryImage, through
// openTestApplications or a fixture runtime's options. A test of the
// protected-name check opens its directory without it, or sets imageTrust
// to read the platform's check.
var admitEveryImage = withImageTrust(func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil })

// openTestApplications is openApplications for a fixture. Its message store
// opens in the same state folder and carries chats when a name moves, as the
// runtime links them.
func openTestApplications(state, owner string, decide func(context.Context, rights.Subject, string, string) (bool, error)) (*applicationDirectory, error) {
	d, err := openApplications(context.Background(), state, owner, decide, admitEveryImage)
	if err != nil {
		return nil, err
	}
	messages, err := openMessageStore(state, d.now)
	if err != nil {
		return nil, err
	}
	d.chatCarry = messages.carryChats
	d.chatKeepCarry = messages.carryChatsByKeep
	d.chatKeepNote = messages.noteLauncherKeep
	return d, nil
}
