package main

import (
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// A caller of the runtime's account in a Background audit session, as an ssh login has is another place: the runtime
// refuses it with caller:another_session. The session function's own rule
// for this system is unchanged; this caller is this test seen from there.
func TestMacBackgroundSessionAnswersAnotherSession(t *testing.T) {
	peer, recheck := nativeSelfPeer(t)
	if _, state := applicationSessionFact(peer); state != sessionSame {
		t.Skipf("not run: this test process is not in the runtime's own session (%v)", state)
	}
	owner := presenceOwnerAccount(t, peer)
	prior := applicationSessionOf
	t.Cleanup(func() { applicationSessionOf = prior })
	applicationSessionOf = func(p *identity.Peer) (string, applicationSessionState) {
		session, _ := prior(p)
		return session, sessionOther
	}
	_, _, err := presenceCaller(t.Context(), peer, nil, recheck, owner)
	if presenceCallerOutcome(err) != "forbidden" || presenceCallerReason(err) != callerAnotherSession {
		t.Fatalf("another session: %v", err)
	}
}
