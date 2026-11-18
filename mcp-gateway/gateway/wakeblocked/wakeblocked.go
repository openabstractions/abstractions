// Package wakeblocked holds the sentence the gateway and the Panel show for a
// chat OA cannot wake.
package wakeblocked

import msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

// Sentence is the one sentence the gateway and the Panel show for
// a chat OA cannot wake: why, and what fixes it. integration names the
// integration whose installer brings the helper, such as "<agent title>
// integration"; empty reads as "its integration". An unknown reason reads
// as a failed wake.
func Sentence(reason msg.WakeBlocked, integration string) string {
	fix := "; reinstall the " + integration + " to fix it."
	if integration == "" {
		fix = "; reinstall its integration to fix it."
	}
	switch reason {
	case msg.WakeBlockedHelperUnsigned:
		return "OA can't wake this chat because its connector isn't signed" + fix
	case msg.WakeBlockedHelperOtherPublisher:
		return "OA can't wake this chat because another publisher signed its connector" + fix
	case msg.WakeBlockedHelperMissing:
		return "OA can't wake this chat because its connector is missing" + fix
	case msg.WakeBlockedWakeUnsupported:
		return "This chat's app can't start a turn by itself, so the chat reads the message when someone next uses it."
	}
	return "OA couldn't wake this chat, so it reads the message when someone next uses it."
}
