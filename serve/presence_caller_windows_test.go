package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

// Ruling 2026-11-28-connector-announce-refusal, 1: every input of the
// presence caller classifier maps to its answer. A real native connection
// supplies the peer; the session seam supplies each session state.
func TestPresenceCallerClassifier(t *testing.T) {
	peer, recheck := applicationV3NativePeer(t)
	owner := ""
	if s, err := presenceCallerSubjectForTest(peer); err != nil {
		t.Fatal(err)
	} else {
		owner = s
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	prior := applicationSessionOf
	t.Cleanup(func() { applicationSessionOf = prior })
	session := func(state applicationSessionState) {
		applicationSessionOf = func(p *identity.Peer) (string, applicationSessionState) {
			value, _ := prior(p)
			return value, state
		}
	}
	for _, c := range []struct {
		name    string
		ctx     context.Context
		peerErr error
		peer    *identity.Peer
		owner   string
		state   applicationSessionState
		recheck func() error
		want    string // "", "unavailable" or "forbidden"
	}{
		{"same session", context.Background(), nil, peer, owner, sessionSame, recheck, ""},
		{"call ended", ended, nil, peer, owner, sessionSame, recheck, "unavailable"},
		{"binding closed", context.Background(), net.ErrClosed, nil, owner, sessionSame, recheck, "unavailable"},
		{"peer gone", context.Background(), identity.ErrPeerGone, nil, owner, sessionSame, recheck, "unavailable"},
		{"peer moved", context.Background(), identity.ErrPeerMoved, nil, owner, sessionSame, recheck, "unavailable"},
		{"no binding transport", context.Background(), identity.ErrNoBinding, nil, owner, sessionSame, recheck, "forbidden"},
		{"no peer", context.Background(), nil, nil, owner, sessionSame, recheck, "unavailable"},
		{"another account", context.Background(), nil, peer, "S-1-5-21-0-0-0-1", sessionSame, recheck, "forbidden"},
		{"caller session unread", context.Background(), nil, peer, owner, sessionUnreadCaller, recheck, "unavailable"},
		{"runtime session unread", context.Background(), nil, peer, owner, sessionUnreadRuntime, recheck, "unavailable"},
		{"another desktop session", context.Background(), nil, peer, owner, sessionOther, recheck, "forbidden"},
		{"no session fact", context.Background(), nil, peer, owner, sessionAbsent, recheck, "forbidden"},
		{"recheck fails", context.Background(), nil, peer, owner, sessionSame, func() error { return net.ErrClosed }, "unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			session(c.state)
			subject, desktop, err := presenceCaller(c.ctx, c.peer, c.peerErr, c.recheck, c.owner)
			got := ""
			if err != nil {
				got = presenceCallerOutcome(err)
			}
			if got != c.want {
				t.Fatal(c.name, got, err)
			}
			if err == nil && (subject.Account == "" || subject.Program == "" || desktop == "") {
				t.Fatal("an admitted caller lacks a subject or session", subject, desktop)
			}
			if err != nil && (subject.Account != "" || desktop != "") {
				t.Fatal("a refused caller carries facts", subject, desktop)
			}
		})
	}

	// Subject derivation failures.
	for _, c := range []struct {
		err  error
		want string
	}{
		{identity.ErrLowIntegrity, "forbidden"},
		{fmt.Errorf("%w (unnamed)", identity.ErrNoProgram), "forbidden"},
		{identity.ErrNoAccount, "forbidden"},
		{identity.ErrNoBinding, "forbidden"},
		{identity.ErrNotProven, "unavailable"},
	} {
		if got := presenceCallerOutcome(subjectReadFailure(c.err)); got != c.want {
			t.Fatal("subject", c.err, got)
		}
	}
	// InboxOpen and InboxOpenChat inspection failures.
	for _, c := range []struct {
		err  error
		want string
	}{
		{&nativeInboxInspectionError{cause: errors.New("alive query failed")}, "unavailable"},
		{errNativeInboxEvidenceExpired, "unavailable"},
		{identity.ErrPeerGone, "unavailable"},
		{identity.ErrPeerMoved, "unavailable"},
		{identity.ErrNoBinding, "forbidden"},
		{identity.ErrLowIntegrity, "forbidden"},
		{identity.ErrNotProven, "unavailable"},
		{sessionReadFailure(sessionUnreadCaller), "unavailable"},
		{sessionReadFailure(sessionOther), "forbidden"},
		{sessionReadFailure(sessionAbsent), "forbidden"},
		{callerUnread(callerFactProcess, identity.ErrNotProven), "unavailable"},
	} {
		if got := presenceCallerOutcome(nativeInboxPeerFailure(c.err)); got != c.want {
			t.Fatal("inbox", c.err, got)
		}
	}
}

func presenceCallerSubjectForTest(peer *identity.Peer) (string, error) {
	if _, _, err := presenceCaller(context.Background(), peer, nil, nil, ""); err == nil {
		return "", errors.New("an empty owner admitted a caller")
	}
	subject, err := credservice.SubjectFromPeer(peer)
	return subject.Account, err
}
