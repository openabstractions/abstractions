package agentconn

import (
	"testing"
)

// An inbox refused with app:not_turned_on makes every tool answer state
// not_turned_on with the sentence naming the app's title; any other
// refusal keeps its own answer, and an opened inbox clears it.
func TestAnAppNotTurnedOnNamesTurnOn(t *testing.T) {
	saved := applicationTitle.Load()
	t.Cleanup(func() { applicationTitle.Store(saved) })
	SetApplicationTitle("OpenCode integration")
	b := &messagesBackend{status: &messagesInboxStatus{admission: newAgentToolAdmission()}}
	b.status.refusedReason = appNotTurnedOnReason
	state, detail := b.NativeToolUnavailable()
	want := "OpenCode integration is not turned on in OpenAbstractions yet. Open OpenAbstractions, go to Apps and press Turn on next to OpenCode integration. This chat continues by itself after that."
	if state != "not_turned_on" || detail != want {
		t.Fatalf("not turned on answered %q %q", state, detail)
	}
	b.status.refusedReason = "caller:another_session"
	if state, _ := b.NativeToolUnavailable(); state == "not_turned_on" {
		t.Fatal("another refusal answered not_turned_on")
	}
	b.status.refusedReason = ""
	if state, _ := b.NativeToolUnavailable(); state == "not_turned_on" {
		t.Fatal("a cleared refusal answered not_turned_on")
	}
}
