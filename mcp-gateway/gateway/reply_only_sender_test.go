package gateway

import "testing"

// A paired computer's message is another agent's, also one whose header
// names no sender; a local message needs its app sender.
func TestEveryPairedComputersMessageStartsAMark(t *testing.T) {
	for _, from := range []string{"", "app:peer"} {
		if name, ok := ReplyOnlySender(from, true); !ok || name != ReplyOnlyRemote+from {
			t.Fatalf("paired %q: %q %v", from, name, ok)
		}
	}
	if _, ok := ReplyOnlySender("", false); ok {
		t.Fatal("a local message without a sender started a mark")
	}
}
