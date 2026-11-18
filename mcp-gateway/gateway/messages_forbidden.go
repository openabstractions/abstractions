package gateway

// MessageForbiddenGuidance is the plain step for a forbidden message
// outcome. Every forbidden result names its cause; an unknown or empty
// reason still says what the person can check. receiver is the app as
// AgentTitleText writes it.
func MessageForbiddenGuidance(receiver, reason string) string {
	if receiver == "" {
		receiver = "that agent app"
	}
	switch reason {
	case "receiver_not_enrolled":
		return "Nothing was sent. " + receiver + "'s OpenAbstractions connector file changed since the person kept it, so OA does not trust it now. Tell the person to open OpenAbstractions Setup and keep " + receiver + "'s connection again, then restart " + receiver + "."
	case "receiver_is_sender":
		return "Nothing was sent. That receiver is this chat's own program or chat. Name another agent app, or one of its other chats."
	case "sender_not_connected":
		return "Nothing was sent. This chat's OpenAbstractions inbox is not open or changed. Call oa_messages_inbox_open with no arguments, then send again."
	case "remote_sender":
		return "Nothing was sent. A paired machine's connection cannot prepare or send local messages."
	case "permission_pending":
		return "Nothing was sent. Five messages to " + receiver + " already wait for the person's answer to OpenAbstractions' permission question. Tell the person to answer the OpenAbstractions popup, then send again."
	case "loop":
		return "Nothing was sent. This conversation has gone too many replies without a question. Send a new message if there is new work."
	}
	return "Nothing was sent. OpenAbstractions refused this message (reason " + reasonOrNone(reason) + "). Tell the person what you tried; they can check OpenAbstractions Setup for " + receiver + "."
}

func reasonOrNone(reason string) string {
	if reason == "" {
		return "none given"
	}
	return reason
}
