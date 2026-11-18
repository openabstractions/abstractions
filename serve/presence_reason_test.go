package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"testing"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/testwait"
	"github.com/openabstractions/abstraction-identity/listen"
)

// nativeSelfPeer is this test process seen through a real native
// connection, with the call's recheck.
func nativeSelfPeer(t *testing.T) (*identity.Peer, func() error) {
	t.Helper()
	// ReceiveFramed retains its context for subsequent native Recheck calls.
	// Keep that call alive for the fixture, with a separate bound for capture.
	// Both end by the test's own deadline.
	lifetime, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	capture, stopCapture := testwait.Context(t)
	defer stopCapture()
	endpoint := shortMediationEndpoint(t)
	// Inside the macOS XPC job the call arrives over XPC, which proves the
	// caller's program; a job namespace's runtime name is free while no
	// runtime of this test runs.
	if namespace, ok := xpcRuntimeNamespace(); ok {
		xpcEndpoint, err := bootstrap.IsolatedXPCEndpoint(namespace, "runtime-v1")
		if err != nil {
			t.Fatal(err)
		}
		endpoint = xpcEndpoint
	}
	skipWithoutProgramProof(t, endpoint)
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ready := make(chan *listen.FramedCall)
	failed := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			failed <- err
			return
		}
		call, err := listen.ReceiveFramed(lifetime, conn, listen.Program, ownedApplicationFrameLimit)
		if err != nil {
			conn.Close()
			failed <- err
			return
		}
		select {
		case ready <- call:
		case <-capture.Done():
			call.Close()
		}
	}()
	if server := fixtureServer(endpoint); server != nil {
		// An XPC request stays active while its caller waits for the reply;
		// this caller waits until the test ends.
		go func() {
			_, _ = (listen.FrameClient{Endpoint: endpoint, Server: server, MaxFrame: ownedApplicationFrameLimit}).ExchangeFrameContext(lifetime, []byte("{}"))
		}()
	} else {
		conn, err := listen.Dial(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if err = listen.WriteFrameTo(conn, []byte("{}"), ownedApplicationFrameLimit); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-failed:
		t.Fatal(err)
	case call := <-ready:
		t.Cleanup(func() { call.Close() })
		peer, err := call.Peer()
		if err != nil {
			t.Fatal(err)
		}
		return peer, call.Recheck
	case <-capture.Done():
		cancel()
		t.Fatal(capture.Err())
	}
	return nil, nil
}

// Every refused caller answers a reason word: each cause of the classifier
// names its own, and no presence method answers forbidden with an empty
// reason.
func TestPresenceRefusalAlwaysHasAReason(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{sessionReadFailure(sessionOther), callerAnotherSession},
		{sessionReadFailure(sessionAbsent), callerNoSessionFact},
		{subjectReadFailure(identity.ErrLowIntegrity), callerLowIntegrity},
		{subjectReadFailure(identity.ErrNoProgram), callerNoProgram},
		{subjectReadFailure(identity.ErrNoAccount), callerNoAccount},
		{subjectReadFailure(identity.ErrNoBinding), callerNoBinding},
		{bindingReadFailure(identity.ErrNoBinding), callerNoBinding},
		{errPresenceCallerRefused, callerAnotherAccount},
	} {
		if !errors.Is(c.err, errPresenceCallerRefused) || presenceCallerOutcome(c.err) != "forbidden" {
			t.Errorf("%v is not a refusal", c.err)
		}
		if got := presenceCallerReason(c.err); got != c.want {
			t.Errorf("%v answers %q, want %q", c.err, got, c.want)
		}
	}
	peer, recheck := nativeSelfPeer(t)
	if _, _, err := presenceCaller(t.Context(), peer, nil, recheck, "another-account"); presenceCallerReason(err) != callerAnotherAccount {
		t.Errorf("another account answers %v", err)
	}
	// The presence methods' own forbidden returns: none is empty.
	empty := regexp.MustCompile(`OutcomeForbidden, ""\)`)
	for _, name := range []string{"applications_host.go", "application_v3_presence_hold.go", "application_v3_gateway_announce.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if loc := empty.FindIndex(raw); loc != nil {
			t.Errorf("%s answers forbidden with no reason at byte %d", name, loc[0])
		}
	}
}

func presenceOwnerAccount(t *testing.T, peer *identity.Peer) string {
	t.Helper()
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil {
		t.Fatal(err)
	}
	return subject.Account
}
