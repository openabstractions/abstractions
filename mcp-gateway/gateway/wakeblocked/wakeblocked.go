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
	case msg.WakeBlockedHopLimit:
		return "Agents had already opened each other " + hopTimes() + " for this request, so the message arrives when the app is opened."
	case msg.WakeBlockedAppClosed:
		return "The app closed right after it was opened, so the message arrives when the app is opened."
	case msg.WakeBlockedWakeUnsupported:
		return "This chat's app can't start a turn by itself, so the chat reads the message when someone next uses it."
	}
	return "OA couldn't wake this chat, so it reads the message when someone next uses it."
}

// AppClosedForSender is what the sending agent reads when the receiving app
// closed right after OA opened it. app is the app's title.
func AppClosedForSender(app string) string {
	return app + " closed right after OpenAbstractions opened it. The message is kept and arrives when " + app + " is opened."
}

// AppClosedForPerson is the same fact as the Panel tells the person.
func AppClosedForPerson(app string) string {
	return app + " closed right after it was opened. Open " + app + " to deliver the message."
}

// WakeHopLimit is how many woken turns in a row one request may cause; a
// message further down that chain opens no app.
const WakeHopLimit = 2

func hopTimes() string {
	if WakeHopLimit == 2 {
		return "twice"
	}
	return "several times"
}

// HopLimitForSender is what the sending agent reads when OA opened no app
// because agents had already opened each other WakeHopLimit times.
func HopLimitForSender(app string) string {
	return app + " was not opened, because agents had already opened each other " + hopTimes() + " for this request. The message is kept and arrives when " + app + " is opened."
}

// HopLimitForPerson is the same fact as the Panel tells the person.
func HopLimitForPerson(app string) string {
	return "Not opened: agents had already opened each other " + hopTimes() + ". Open " + app + " to deliver the message."
}
