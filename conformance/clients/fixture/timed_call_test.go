package fixture

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

type timedCallTransport func([]byte) ([]byte, error)

func (t timedCallTransport) ExchangeFrame(frame []byte) ([]byte, error) { return t(frame) }

const timedFixtureCapability = "fixture.timed-call"

// The held header spans a full second against a one-millisecond retime unit.
const timedFixtureFirstRequest = time.Second

// One five-second ABI call, with ten seconds for child startup and teardown.
const timedFixtureLimit = 15 * time.Second

type timedCallResolver struct{}

func (timedCallResolver) Resolve(request wire.ResolveRequest) (wire.ResolveResult, error) {
	if request.Capability != timedFixtureCapability || request.Scope != wire.ScopeLocal ||
		len(request.Contracts) != 1 || request.Contracts[0] != "fixture/timed-call@1" {
		return wire.ResolveResult{}, fmt.Errorf("unexpected typed request: %+v", request)
	}
	return wire.ResolveResult{Status: wire.ResolutionStatusUnavailable}, nil
}

func (timedCallResolver) ResolveOnMachine(wire.ResolveRequest, string) (wire.ResolveResult, error) {
	return wire.ResolveResult{}, errors.New("unexpected ResolveOnMachine call")
}

type timedCallListener struct {
	listen.Listener
	repeat      bool
	connections atomic.Int32
	markers     atomic.Int32
}

type timedCallDeadlineConn interface {
	listen.Conn
	SetDeadline(time.Time) error
	SetReadDeadline(time.Time) error
}

func (l *timedCallListener) Accept() (listen.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.connections.Add(1) != 1 || !l.repeat {
		return conn, nil
	}
	stream, ok := conn.(timedCallDeadlineConn)
	if !ok {
		conn.Close()
		return nil, errors.New("fixture endpoint has no stream deadline")
	}
	return &timedCallHeldRequest{timedCallDeadlineConn: stream, markers: &l.markers}, nil
}

// Hold delivery of the first accepted session's first request header until
// the real listener's read deadline. The session owner writes the marker
// itself. Hello, process binding, native writes and the entire retry are real.
type timedCallHeldRequest struct {
	timedCallDeadlineConn
	deadline time.Time
	accepted bool
	markers  *atomic.Int32
}

func (c *timedCallHeldRequest) SetDeadline(deadline time.Time) error {
	c.deadline = deadline
	return c.timedCallDeadlineConn.SetDeadline(deadline)
}

func (c *timedCallHeldRequest) Read(buf []byte) (int, error) {
	if !c.accepted {
		return c.timedCallDeadlineConn.Read(buf)
	}
	time.Sleep(time.Until(c.deadline))
	return 0, os.ErrDeadlineExceeded
}

func (c *timedCallHeldRequest) Write(buf []byte) (int, error) {
	n, err := c.timedCallDeadlineConn.Write(buf)
	if err == nil && n == 4 && len(buf) == 4 {
		switch binary.BigEndian.Uint32(buf) {
		case 1<<31 | 1<<29 | listen.CapabilityTimeout: // IPC-S6 accepted hello advertising timeout_ms.
			c.accepted = true
		case 0xffffffff: // IPC-S4 closing marker, with no request dispatched.
			c.markers.Add(1)
		}
	}
	return n, err
}

type timedCallObservation struct {
	frame      []byte
	limited    bool
	dispatched int
	err        error
}

func observeTimedCall(ctx context.Context, listener listen.Listener) timedCallObservation {
	conn, err := listener.Accept()
	if err != nil {
		return timedCallObservation{err: err}
	}
	need := identity.Need{User: identity.ProofKernel, Process: identity.ProofPID, Path: identity.ProofPID}
	call, err := listen.ReceiveFramed(ctx, conn, need, 4096)
	if err != nil {
		return timedCallObservation{err: err}
	}
	defer call.Close()
	seen := timedCallObservation{frame: call.Frame}
	wait := call.WaitContext()
	receiveDeadline, _ := wait.Deadline()
	dispatcher := wire.ResolverDispatcher{HandlerFor: func(ctx context.Context) wire.Resolver {
		seen.dispatched++
		deadline, ok := ctx.Deadline()
		seen.limited = ok && deadline.Before(receiveDeadline)
		return timedCallResolver{}
	}}
	reply, err := dispatcher.ExchangeFrameContext(wait, call.Frame)
	if err == nil {
		err = call.Reply(reply)
	}
	seen.err = err
	return seen
}

func timedCallRequest(t *testing.T) (wire.ResolveRequest, []byte) {
	t.Helper()
	request := wire.ResolveRequest{
		Capability: timedFixtureCapability, Scope: wire.ScopeLocal,
		Contracts: []string{"fixture/timed-call@1"}, Guarantees: []string{},
	}
	reference := wire.ResolverDispatcher{Handler: timedCallResolver{}}
	var plain []byte
	client := wire.NewResolverClient(timedCallTransport(func(frame []byte) ([]byte, error) {
		plain = frame
		return reference.ExchangeFrame(frame)
	}))
	if _, err := client.Resolve(request); err != nil {
		t.Fatal(err)
	}
	return request, plain
}

func TestNativeTimedCallThroughTypedGo(t *testing.T) {
	probe := os.Getenv("OA_NATIVE_TIMED_CALL_PROBE")
	if probe == "" {
		t.Skip("set OA_NATIVE_TIMED_CALL_PROBE to the staged C consumer")
	}
	if !filepath.IsAbs(probe) {
		t.Fatal("OA_NATIVE_TIMED_CALL_PROBE must be an absolute path")
	}
	request, plain := timedCallRequest(t)
	marker := int64(9876543210)
	template, err := wire.RetimedFrame(plain, &marker)
	if err != nil {
		t.Fatal(err)
	}
	head, tail, found := bytes.Cut(template, []byte("9876543210"))
	if !found {
		t.Fatal("generated timed request omitted the retime placeholder")
	}
	for _, mode := range []struct {
		name        string
		sessions    bool
		capability  uint32
		retimes     int
		connections int32
		markers     int32
	}{
		{"bit-zero", true, listen.CapabilityTimeout, 1, 1, 0},
		{"no-bit", true, 0, 0, 1, 0},
		{"single", false, 0, 0, 1, 0},
		{"repeat", true, listen.CapabilityTimeout, 2, 2, 1},
	} {
		t.Run(mode.name, func(t *testing.T) {
			testNativeTimedCall(t, probe, plain, head, tail, request, mode.sessions,
				mode.capability, mode.retimes, mode.connections, mode.markers)
		})
	}
}

type timedCallFixture struct {
	endpoint string
	ctx      context.Context
	result   <-chan timedCallObservation
	physical *timedCallListener
}

func startTimedCallFixture(t *testing.T, sessions bool, capability uint32, repeat bool) timedCallFixture {
	t.Helper()
	// Keep the full Unix socket path below the native limit for long subtest names.
	dir, err := os.MkdirTemp("", "oa-timed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	endpoint := Endpoint(dir, "timed")
	stream, err := listen.Listen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	physical := &timedCallListener{Listener: stream, repeat: repeat}
	var listener listen.Listener = physical
	if sessions {
		listener = listen.Sessions(physical, listen.SessionOptions{
			Capabilities: capability,
			FirstRequest: timedFixtureFirstRequest,
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), timedFixtureLimit)
	result := make(chan timedCallObservation, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- observeTimedCall(ctx, listener)
	}()
	t.Cleanup(func() {
		cancel()
		listener.Close()
		<-done
	})
	return timedCallFixture{endpoint: endpoint, ctx: ctx, result: result, physical: physical}
}

func (f timedCallFixture) observe(t *testing.T) timedCallObservation {
	t.Helper()
	select {
	case seen := <-f.result:
		return seen
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
		return timedCallObservation{}
	}
}

func testNativeTimedCall(t *testing.T, probe string, plain, head, tail []byte, request wire.ResolveRequest,
	sessions bool, capability uint32, wantRetimes int, wantConnections, wantMarkers int32,
) {
	t.Helper()
	fixture := startTimedCallFixture(t, sessions, capability, wantMarkers != 0)
	cmd := exec.CommandContext(fixture.ctx, probe, fixture.endpoint, string(plain), string(head), string(tail))
	out, err := Output(fixture.ctx, cmd)
	if err != nil {
		t.Fatalf("C consumer: %v\n%s", err, out)
	}
	header, reply, ok := bytes.Cut(out, []byte("\n"))
	var n int
	var first, second int64
	if !ok {
		t.Fatalf("missing C timing report: %q", out)
	}
	if _, err := fmt.Sscanf(string(header), "%d %d %d", &n, &first, &second); err != nil || n != wantRetimes {
		t.Fatalf("C timing report %q, want %d retimes: %v", header, wantRetimes, err)
	}
	if (n > 0 && (first <= 0 || first > 5000)) || (n == 2 && (second <= 0 || second >= first)) {
		t.Fatalf("invalid remaining budgets in %q", header)
	}
	received := plain
	if n > 0 {
		last := first
		if n == 2 {
			last = second
		}
		received, err = wire.RetimedFrame(plain, &last)
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := fixture.observe(t)
	if seen.err != nil || !bytes.Equal(seen.frame, received) || seen.limited != (n != 0) || seen.dispatched != 1 {
		t.Fatalf("typed Go exchange: frame %q, deadline limited %v, dispatches %d, error %v",
			seen.frame, seen.limited, seen.dispatched, seen.err)
	}
	typed := wire.NewResolverClient(timedCallTransport(func([]byte) ([]byte, error) { return reply, nil }))
	if reply, err := typed.Resolve(request); err != nil || reply.Status != wire.ResolutionStatusUnavailable || reply.Reference != nil {
		t.Fatalf("C reply did not decode as the typed Go response: %+v, %v", reply, err)
	}
	if connections, markers := fixture.physical.connections.Load(), fixture.physical.markers.Load(); connections != wantConnections || markers != wantMarkers {
		t.Fatalf("physical connections/closing markers = %d/%d, want %d/%d",
			connections, markers, wantConnections, wantMarkers)
	}
	t.Logf("one typed Go dispatch, %d ABI retimes (%d, %d ms), %d connections, %d closing markers",
		n, first, second, wantConnections, wantMarkers)
}
