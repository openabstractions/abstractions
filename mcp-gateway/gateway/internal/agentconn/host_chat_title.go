package agentconn

import appservice "github.com/openabstractions/abstraction-facade/go/service/applications"

// Only the vendor's explicit summary name supplies a title. Missing or
// oversized names remain unnamed; paths and prompt excerpts supply no fallback.
func hostChatTitle(value string) string {
	title, _ := appservice.NormalizeChatTitle(value)
	return title
}
