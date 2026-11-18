package main

import "testing"

// The Apps row says the app runs while a chat of it holds an open inbox,
// counts those chats, and goes back to what the helper answered once the
// chat's inbox closes.
func TestTheAppsRowRunsWhileAChatOfTheAppIsOpen(t *testing.T) {
	run, host, _ := connectAppRun(t, `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`)
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.Running || row.Chats != 0 {
		t.Fatalf("with no chat open the row reads %+v", row)
	}
	// The test's own book of open inboxes; the runtime's comes back
	// before the run closes.
	run.d.mu.Lock()
	saved := run.d.nativeInboxes
	run.d.nativeInboxes = &nativeInboxBook{d: run.d, rows: map[string]*nativeInbox{}}
	run.d.mu.Unlock()
	t.Cleanup(func() {
		run.d.mu.Lock()
		run.d.nativeInboxes = saved
		run.d.mu.Unlock()
	})
	run.d.mu.Lock()
	run.d.nativeInboxes.rows["chat-1"] = &nativeInbox{application: "oa-codex-integration", chatID: "chat-1"}
	run.d.mu.Unlock()
	run.d.connections.wake()
	if row := connectionRowOf(t, run); !row.Running || row.Chats != 1 {
		t.Fatalf("with one chat open the row reads %+v", row)
	}
	run.d.mu.Lock()
	delete(run.d.nativeInboxes.rows, "chat-1")
	run.d.mu.Unlock()
	run.d.connections.wake()
	if row := connectionRowOf(t, run); row.Running || row.Chats != 0 {
		t.Fatalf("after the chat closed the row reads %+v", row)
	}
}
