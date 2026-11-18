package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// An open action approval that names a busy chat as its asking chat reads
// as waiting for the person; another chat of the same app keeps its own
// statement, and an inbox that closed reads absent.
func TestOpenApprovalReadsWaitingForPerson(t *testing.T) {
	var c chatActivities
	c.state("agent", "native-a", "i1", msg.ChatActivityBusy)
	c.state("agent", "native-b", "i2", msg.ChatActivityBusy)
	c.askPerson(func(contextName string) bool { return contextName == "native-a" })
	if got := c.of("app:agent", "native-a"); got == nil || *got != msg.ChatActivityWaitingForPerson {
		t.Fatal("the asking chat", got)
	}
	if got := c.of("app:agent", "native-b"); got == nil || *got != msg.ChatActivityBusy {
		t.Fatal("another chat", got)
	}
	c.endInstance("agent", "native-a", "i1")
	if got := c.of("app:agent", "native-a"); got != nil {
		t.Fatal("a closed inbox", got)
	}
}
