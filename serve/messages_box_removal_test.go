package main

import (
	"context"
	"testing"
	"time"
)

// A box the runtime sees removed leaves no retained chat listed; another
// box's chats stay listed and routable.
func TestRemovedBoxRetiresItsRetainedChats(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const account, program = launcherTestAccount, launcherTestProgram
	removed, kept := launcherTestBox, launcherTestOtherBox
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, removed, []messageRetainedChat{{VendorChat: "removed-a", Title: "A"}, {VendorChat: "removed-b", Title: "B"}}, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, kept, []messageRetainedChat{{VendorChat: "kept", Title: "Kept"}}, true); err != nil {
		t.Fatal(err)
	}
	listed := func() map[string]int {
		rows, err := s.retainedChats(ctx, account, program)
		if err != nil {
			t.Fatal(err)
		}
		boxes := map[string]int{}
		for _, row := range rows {
			boxes[row.LauncherBox]++
		}
		return boxes
	}
	if boxes := listed(); boxes[removed] != 2 || boxes[kept] != 1 {
		t.Fatalf("roster before removal: %v", boxes)
	}
	followBoxRemovals(ctx, s)
	boxRemovals.publish(removed)
	eventually(t, 5*time.Second, "removed box's retirement settling", func() bool {
		roster, err := s.launcherRoster(ctx, account, program)
		return err == nil && !roster.holdsBox(removed)
	})
	if boxes := listed(); boxes[removed] != 0 || boxes[kept] != 1 {
		t.Fatalf("another box lost its chat: %v", boxes)
	}
	name := s.chatContextName(account, program, "removed-a")
	if _, err := s.launcherDeliveryTarget(ctx, account, program, name); err != errMessageChatRetired {
		t.Fatal("removed box's chat stayed routable", err)
	}
}
