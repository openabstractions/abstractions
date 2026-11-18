package main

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
	if !s.onHostEnd(func() { cancel(errAgentHostClosed) }) {
		cancel(errAgentHostClosed)
	}
	return ctx
}

// onHostEnd registers end to run when the host closes stdin. It reports
// false when the host already has.
func (s *agentStdio) onHostEnd(end func()) bool {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	select {
	case <-s.inputEnded:
		return false
	default:
	}
	s.hostEnds = append(s.hostEnds, end)
	return true
}

// agentHostClosed reports whether ctx ended because the host closed stdio.
func agentHostClosed(ctx context.Context) bool {
	return ctx.Err() != nil && context.Cause(ctx) == errAgentHostClosed
}
