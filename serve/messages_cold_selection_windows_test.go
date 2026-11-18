package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The receiver's start target is selected under the receiver's owner before
// any sender consent: a sender snapshot that names another account still
// reaches the receiver's selection and wakes nothing.
func TestMessagesColdSelectionUsesReceiverOwnerBeforeSenderConsent(t *testing.T) {
	h, key, record, calls := chatStartFixture(t)
	session := h.directory.messageStartSession
	selected := 0
	h.directory.messageStartSession = func() (string, error) { selected++; return session() }
	asked := 0
	h.messageRights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	snapshot := *record
	snapshot.Actor.Account = "foreign-sender-account"
	if err := h.progressMessageStartSettled(t.Context(), key, &snapshot); err != nil {
		t.Fatal(err)
	}
	if selected == 0 || calls.Load() != 0 {
		t.Fatal("receiver lookup used sender account or granted start", selected, asked, calls.Load())
	}
}
