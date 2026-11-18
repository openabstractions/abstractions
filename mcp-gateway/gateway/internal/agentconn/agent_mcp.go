package agentconn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"os"
	"runtime"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The manifest beside the helper image names its routing label only.
// Native registration/enrollment and opened Inbox admission are required
// before a Messages backend is constructed.
func dedicatedAgentApplication(program string) string {
	return integrations.HelperLabel(program, runtime.GOOS)
}

func freshAgentContext(random io.Reader) (string, error) {
	var value [16]byte
	if _, err := io.ReadFull(random, value[:]); err != nil {
		return "", err
	}
	return "native-" + hex.EncodeToString(value[:]), nil
}

func newAgentContext() (string, error) { return freshAgentContext(rand.Reader) }

func agentContext(explicit string) (string, error) {
	if explicit == "" {
		return newAgentContext()
	}
	if !chatpresence.RoutingContext.MatchString(explicit) {
		return "", errors.New("invalid inbox context")
	}
	return explicit, nil
}

// One connection owns one native context for the whole life of its MCP stdio
// connection (owner, 2026-11-01). The server answers from the first byte;
// tools answer a typed unavailable until presence admits the context, and
// again after any loss until presence re-admits it. Only the host closing
// stdio, or the process being stopped, ends the server; presence then
// withdraws the instance. A final verdict parks the connection: tools answer
// refused and the record says so (parkAgentConnection). The opaque context is
// not a vendor session ID and supplies no reconnect or idle-wake guarantee.
func serveAgentConnection(ctx context.Context, presence func(context.Context), backend gateway.Backend,
	serve func(context.Context, gateway.Backend) error) error {
	if backend == nil {
		err := errors.New("native Messages backend unavailable")
		diagnostic.Observe(ctx, "connection_end", err)
		return err
	}
	// A connection handed to a successor keeps only its relay.
	presenceCtx, cancelPresence := untilTransferred(ctx, agentStdioFrom(ctx))
	defer cancelPresence()
	presenceDone := make(chan struct{})
	go func() {
		defer close(presenceDone)
		presence(presenceCtx)
	}()
	err := serve(ctx, backend)
	if ctx.Err() != nil && !agentHostClosed(ctx) {
		diagnostic.Observe(ctx, "parent_end", ctx.Err())
	} else {
		// A normally completed SDK Run observes stdio EOF; it supplies no
		// evidence about the host's reason for closing its input. The host
		// closing stdin also cancels ctx, which is that same EOF.
		observed := err
		if observed == nil || ctx.Err() != nil && errors.Is(observed, context.Canceled) {
			observed = io.EOF
		}
		diagnostic.Observe(ctx, "stdio_end", observed)
	}
	cancelPresence()
	<-presenceDone
	return errors.Join(err, ctx.Err())
}

// parkAgentConnection records a final verdict while the connection keeps
// serving (ruling 2026-11-26, 1): one stderr line naming the verdict and the
// step, and the lifecycle row's admission_end. The line carries fixed words
// only, never error text from the runtime.
func parkAgentConnection(ctx context.Context, verdict error) {
	if ctx.Err() != nil {
		return
	}
	step := chatpresence.Step(verdict)
	if !chatpresence.ValidStep(step) {
		step = "admission"
	}
	// The source and chat presences of one connection may both reach a
	// final verdict; the first to park the record writes the one line.
	if !diagnostic.AdmissionEnd(ctx, verdict) {
		return
	}
	//unchecked: diagnostic line; stderr has no fallback destination
	fmt.Fprintln(agentStderr, fmt.Sprintf("openabstractions-mcp pid=%d: OpenAbstractions refused this chat's admission (%s at %s); tools answer refused until the host closes this connection", os.Getpid(), chatpresence.Verdict(verdict), step))
}

// agentStderr receives the helper's diagnostic lines; tests capture it.
var agentStderr io.Writer = os.Stderr

// Drop only the deliberate local cancellation leaf. Preserve failed withdrawal
// and all other errors joined with it, rather than hiding unknown cleanup.
func agentPresenceCompletion(err error, intentional bool) error {
	if !intentional || err == nil {
		return err
	}
	if err == context.Canceled {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var kept []error
		for _, part := range joined.Unwrap() {
			kept = append(kept, agentPresenceCompletion(part, true))
		}
		return errors.Join(kept...)
	}
	return err
}
