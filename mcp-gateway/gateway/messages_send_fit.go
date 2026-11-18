package gateway

import (
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// messageSubjectRunes and messageSubjectBytes are the subject a receiver's
// header shows: at most 80 characters and 320 UTF-8 bytes.
const (
	messageSubjectRunes = 80
	messageSubjectBytes = 320
	// messageBodyBytes is the body every 0.9 reader accepts.
	messageBodyBytes = 8192
)

// messageBodyOver is the refusal of a body longer than every reader accepts.
const messageBodyOver = "The message is over 8192 bytes. Send it in parts."

// fitMessageSubject shortens a long subject at a character boundary with an
// ellipsis and puts the full subject on the body's first line. A body over
// 8192 bytes, counted after that line, is refused with nothing sent.
func fitMessageSubject(in *MessagesSendInput) *mcp.CallToolResult {
	subject := in.Subject
	if utf8.ValidString(subject) && (utf8.RuneCountInString(subject) > messageSubjectRunes || len(subject) > messageSubjectBytes) {
		in.Subject = shortenMessageSubject(subject)
		in.Body = subject + "\n" + in.Body
	}
	if len(in.Body) <= messageBodyBytes {
		return nil
	}
	out := wire.SendResult{Outcome: wire.OutcomeInvalid, Reason: "body_too_large"}
	r := messageEncodedContent(wire.EncodeSendResult(&out))
	r.Content = append(r.Content, assistantText(messageBodyOver))
	return r
}

func shortenMessageSubject(subject string) string {
	const ellipsis = "…"
	var b strings.Builder
	runes := 0
	for _, c := range subject {
		if runes+1 >= messageSubjectRunes || b.Len()+utf8.RuneLen(c)+len(ellipsis) > messageSubjectBytes {
			break
		}
		b.WriteRune(c)
		runes++
	}
	return strings.TrimRight(b.String(), " ") + ellipsis
}
