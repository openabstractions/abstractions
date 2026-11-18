package main

import (
	"context"
	"log/slog"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
)

// replyLogged sends a dispatched reply. Every dispatch place in serve sends
// its reply through it, so every refusal that leaves the runtime has a line.
func replyLogged(ctx context.Context, call *listen.FramedCall, reply []byte) error {
	logRefusedReply(ctx, reply, call.Caller.String())
	return call.Reply(reply)
}

// logRefusedReply writes one line when the reply refuses: the contract, the
// method, the outcome word and the caller. The refusing site's own line keeps
// the stage and the underlying error.
func logRefusedReply(ctx context.Context, reply []byte, caller string) {
	if service, method, word, refused := wire.ServiceReplyOutcome(reply); refused {
		slog.InfoContext(ctx, "serve: a call was refused", "contract", service, "method", method,
			"outcome", word, "caller", caller)
	}
}
