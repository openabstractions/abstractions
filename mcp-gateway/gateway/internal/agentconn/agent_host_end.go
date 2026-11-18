package agentconn

import (
	"context"
	"fmt"
	"io"
)

// errAgentHostClosed is the cause endWithAgentHost gives its context: the
// host closed the helper's stdin, an ordinary stdio end.
var errAgentHostClosed = fmt.Errorf("agent host closed stdio: %w", io.EOF)

// endWithAgentHost returns ctx cancelled once the host has closed the
// helper's stdin and the helper has ended its local server. A helper serves
// one host connection, and nothing reaches it after that. Cancelling the
// process context ends presence, receivers and held chats, and a helper left
// behind by an earlier build exits instead of keeping its loops running.
func endWithAgentHost(ctx context.Context, s *agentStdio) context.Context {
	if s == nil {
		return ctx
	}
	ctx, cancel := context.WithCancelCause(withAgentStdio(ctx, s))
	// The host reader cancels ctx itself, before it ends the local server,
	// so the server's end always carries the host's cause.
	if !s.OnHostEnd(func() { cancel(errAgentHostClosed) }) {
		cancel(errAgentHostClosed)
	}
	return ctx
}

// untilTransferred is ctx ended also when s hands the host's connection to
// a successor. Presence, receivers and runtime watches run on it; the relay
// and the local server's stdio run on ctx.
func untilTransferred(ctx context.Context, s *agentStdio) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if s == nil || s.Relay == nil {
		return ctx, cancel
	}
	go func() {
		select {
		case <-s.Transferred():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// agentHostClosed reports whether ctx ended because the host closed stdio.
func agentHostClosed(ctx context.Context) bool {
	return ctx.Err() != nil && context.Cause(ctx) == errAgentHostClosed
}
