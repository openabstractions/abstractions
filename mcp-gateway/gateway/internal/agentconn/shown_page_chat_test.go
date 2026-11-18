package agentconn

import "testing"

// The shown page travels with the chat it came from: once pages of two
// chats were shown, the successor's first read carries none, and every
// page not acknowledged is offered again.
func TestShownPageIsCarriedForItsChatOnly(t *testing.T) {
	s := &agentStdio{}
	s.notePage("chat-a", "cursor-1")
	if got := s.shownPage(); got != "cursor-1" {
		t.Fatalf("one chat's shown page: %q", got)
	}
	s.notePage("chat-a", "")
	if got := s.shownPage(); got != "" {
		t.Fatalf("a page the host was not shown: %q", got)
	}
	s.notePage("chat-b", "cursor-2")
	if got := s.shownPage(); got != "" {
		t.Fatalf("pages of two chats carried %q", got)
	}
}
