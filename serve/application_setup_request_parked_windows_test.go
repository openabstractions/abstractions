package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

type nativeSetupReceiveTransport struct {
	ctx     context.Context
	session *listen.FrameSession
	frames  atomic.Int32
}

func (*nativeSetupReceiveTransport) ExchangeFrame([]byte) ([]byte, error) {
	return nil, errors.New("ReceiveSetupRequest selected the ordinary native sender")
}

func (s *nativeSetupReceiveTransport) ExchangeFrameParked(frame []byte, _ func(int64) ([]byte, error), encode func(*int64) ([]byte, error)) ([]byte, bool, error) {
	return s.session.ExchangeFrameParkedContext(s.ctx, frame, func(int64) ([]byte, error) {
		return nil, errors.New("ReceiveSetupRequest selected a timed native session")
	}, func(budget *int64) ([]byte, error) {
		if budget != nil || encode == nil {
			return nil, errors.New("ReceiveSetupRequest lacks an undated parked encoder")
		}
		body, err := encode(budget)
		if err == nil {
			s.frames.Add(1)
		}
		return body, err
	})
}

func TestReceiveSetupRequestNativeParkedPastOrdinaryWait(t *testing.T) {
	peer, _ := applicationV3NativePeer(t)
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{ActionApplicationManage, rightspolicy.ActionQuestionAsk})
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{ActionApplicationManage, rightspolicy.ActionQuestionAsk} {
		if err := policy.Set(subject, action, "account", true); err != nil {
			t.Fatal(err)
		}
	}
	// The native connection proves the caller. The test supplies only its
	// retained declaration and operator roster, as the synchronous Setup test does.
	mark := setupKeptHelper(subject.Program)
	mark.Agent.Account = subject.Account
	directory := &applicationDirectory{
		owner: subject.Account,
		descriptors: map[string]wire.ApplicationDescriptor{
			"fixture": {Name: "fixture", Program: subject.Program, Title: "Fixture"},
		},
		unconfirmed: map[string]selfMark{"fixture": mark},
		operator:    func(program string) bool { return identity.SameSubjectProgram(program, subject.Program) },
		decide: func(ctx context.Context, by rights.Subject, action, resource string) (bool, error) {
			result := policy.DecideContext(ctx, by, action, resource)
			return result.Outcome == rights.DecisionOutcomePermitted, nil
		},
	}
	endpoint := shortMediationEndpoint(t)
	native, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	bound, cancel := context.WithTimeout(ctx, setupReadWait+15*time.Second)
	defer cancel()
	h := &applicationsHost{
		listener: listen.SessionsWithParkedWait(native, listen.SessionOptions{Capabilities: listen.CapabilityTimeout}),
		directory: directory, v3: &applicationV3Gateway{},
		registrationRights: &runtimeRights{owner: subject.Account, policy: policy},
		owner: subject.Account, ctx: ctx, cancel: stop, slots: listen.NewCallAdmission(listen.DefaultMaxSessions),
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	defer func() {
		h.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	expected := runtimeExpectation(t)
	transport := listen.FrameClient{Endpoint: endpoint, Server: &expected, Timeout: setupReadWait + listen.DefaultFrameTimeout}
	parked, leave := context.WithCancel(ctx)
	defer leave()
	session, err := transport.OpenSession(parked)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	kept := &nativeSetupReceiveTransport{ctx: parked, session: session}
	presenter := applications.NewApplicationsClient(kept)
	ordinary := applications.NewApplicationsClient(transport.WithContext(bound))
	type answer struct {
		read applications.SetupRequestRead
		err  error
	}
	start := func(after string) <-chan answer {
		reply := make(chan answer, 1)
		go func() {
			read, err := presenter.ReceiveSetupRequest(after)
			reply <- answer{read, err}
		}()
		return reply
	}
	gate := h.setup.changeGate()
	waitForPark := func(frame int32, reply <-chan answer) {
		t.Helper()
		until := time.NewTicker(time.Millisecond)
		defer until.Stop()
		for gate.Waiting() != 1 || kept.frames.Load() != frame {
			select {
			case result := <-reply:
				t.Fatalf("ReceiveSetupRequest answered before parking: %+v", result)
			case <-until.C:
			case <-bound.Done():
				t.Fatal(bound.Err())
			}
		}
	}
	receive := func(reply <-chan answer) answer {
		t.Helper()
		select {
		case result := <-reply:
			return result
		case <-bound.Done():
			t.Fatal(bound.Err())
			return answer{}
		}
	}

	reply := start("")
	waitForPark(1, reply)
	quiet := time.NewTimer(setupReadWait + 250*time.Millisecond)
	defer quiet.Stop()
	select {
	case <-quiet.C:
	case result := <-reply:
		t.Fatalf("idle parked read answered at its ordinary wait: %+v", result)
	case <-bound.Done():
		t.Fatal(bound.Err())
	}
	if result, err := ordinary.RequestSetup("code"); err != nil || result.Outcome != applications.SetupOutcomeAsked {
		t.Fatalf("native app request: %+v %v", result, err)
	}
	received := receive(reply)
	if received.err != nil || received.read.Outcome != applications.OutcomePage || received.read.Request == nil ||
		received.read.Request.Use != "code" || received.read.Request.Application != "Fixture" {
		t.Fatalf("presenter did not receive the new request: %+v", received)
	}
	id := received.read.Request.ID
	reply = start(id)
	waitForPark(2, reply)
	h.setup.mu.Lock()
	acked := h.setup.pending == nil && h.setup.lastReceived == id &&
		h.setup.lastRequest != nil && *h.setup.lastRequest == *received.read.Request
	h.setup.mu.Unlock()
	if !acked {
		t.Fatal("parked after lost the acknowledged request's in-flight receipt")
	}
	if err := policy.Revoke(subject, ActionApplicationManage, "account"); err != nil {
		t.Fatal(err)
	}
	revoked := receive(reply)
	if revoked.err != nil || revoked.read.Outcome != applications.OutcomeForbidden || revoked.read.Request != nil {
		t.Fatalf("parked read did not end on Rights revocation: %+v", revoked)
	}
	if err := policy.Set(subject, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	reply = start(id)
	waitForPark(3, reply)
	leave()
	cancelled := receive(reply)
	if !errors.Is(cancelled.err, context.Canceled) && !errors.Is(cancelled.err, io.EOF) && !listen.CallerClosed(cancelled.err) {
		t.Fatalf("closing the Presenter did not cancel its repeated after read: %+v", cancelled)
	}
	h.setup.mu.Lock()
	preserved := h.setup.pending == nil && h.setup.lastReceived == id &&
		h.setup.lastRequest != nil && h.setup.lastRequest.ID == id
	h.setup.mu.Unlock()
	if !preserved {
		t.Fatal("repeating after mutated the acknowledged request")
	}
}
