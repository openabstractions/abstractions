//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// movedPairedRun is a move from an older release whose store holds a
// question a paired PC sent to the app's former program.
type movedPairedRun struct {
	run              *unsignedRun
	old, installed   string
	chats            olderChats
	host             *applicationsHost
	store            *messageStore
	peer, oldKey     string
	newKey, question string
}

func movedPairedQuestion(t *testing.T, release olderChatRelease) *movedPairedRun {
	t.Helper()
	state := pairingStateFixture(t)
	identity, _, err := state.identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(identity.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	local := pairingKey(leaf)
	peerCert, _ := pairingStatePeer(t)
	peer := pairingKey(peerCert)
	var transcript, namespace [32]byte
	rand.Read(transcript[:])
	rand.Read(namespace[:])
	rev, _ := pairingStateRead(t, state)
	if _, err := state.change(t.Context(), rev, func(d *pairingDocument) error {
		d.Peers[peer] = pairingPeerRecord{Certificate: peerCert.Raw, Transcript: transcript, State: "active", RightsEffect: "fixture"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := &movedPairedRun{peer: peer}
	movedChatsSenderEnv = func(app, key string) []string {
		m.oldKey = key
		return []string{"OA_OC_PEER=" + peer, "OA_OC_LOCAL=" + local, "OA_OC_GENERATION=" + hex.EncodeToString(transcript[:]),
			"OA_OC_NAMESPACE=" + hex.EncodeToString(namespace[:]), "OA_OC_RECEIVER_KEY=" + key, "OA_OC_TO=app:" + app}
	}
	t.Cleanup(func() { movedChatsSenderEnv = nil })
	m.run, m.old, m.installed, m.chats = movedClaudeChats(t, release, "", func(*unsignedRun, string, olderChats) {})
	if m.chats.Sent == "" {
		t.Fatal("the older release queued no paired question")
	}
	m.store = chatStoreOf(t, m.run)
	policy := m.run.f.a.rights
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: "remote:" + peer}, ActionApplicationMessage, "app:oa-claude-integration", true); err != nil {
		t.Fatal(err)
	}
	saved := policy.messagePairing
	policy.messagePairing = state
	t.Cleanup(func() { policy.messagePairing = saved })
	m.host = &applicationsHost{directory: m.run.d, messages: m.store, messagePairing: state, messageRights: policy, owner: m.run.d.owner}
	var image applicationAgentImage
	if view := m.run.d.currentAgentEnrollmentImage(m.run.ctx, "oa-claude-integration", &image); view.Enrollment == nil || !oasetup.SamePrograms(image.Program, m.installed) {
		t.Fatalf("the installed program's enrollment: %+v %+v", view, image)
	}
	m.newKey = image.Key
	if m.newKey == m.oldKey {
		t.Fatal("the move kept the image key")
	}
	m.question = m.chats.Sent
	return m
}

func (m *movedPairedRun) record(t *testing.T) (*messageRecord, string) {
	t.Helper()
	record, key, err := m.store.readByID(m.run.ctx, m.question)
	if err != nil || record == nil {
		t.Fatalf("the paired question: %v %v", record, err)
	}
	return record, key
}

// A question a paired PC sent before the move, in a store the older
// release wrote, reaches the installed program once after the move.
func TestPairedQuestionFollowsAMovedApp(t *testing.T) {
	for _, release := range olderChatReleases(t) {
		t.Run(release.name, func(t *testing.T) {
			m := movedPairedQuestion(t, release)
			record, key := m.record(t)
			state, permitted, err := m.host.reconcileRemoteMessage(m.run.ctx, key, record)
			if err != nil || !permitted || state.Refused {
				t.Fatalf("the paired question after the move: %+v %v %v", state, permitted, err)
			}
			owner := messageDeliveryOwner("windows:1", "installed", identity.Process{})
			page := pageFor(t, m.run, m.store, m.installed, m.chats.Plan, owner, "")
			if got := pageBodies(page); !slices.Equal(got, []string{"waiting before the move"}) {
				t.Fatalf("the installed program's page: %v", got)
			}
			if again := pageBodies(pageFor(t, m.run, m.store, m.installed, m.chats.Plan, owner, page.Cursor)); len(again) != 0 {
				t.Fatalf("the paired question came twice: %v", again)
			}
		})
	}
}

// The rule a paired record's progress and a paired reply share: a record for
// the app's current program needs that image's key, and a record for another
// program needs the chat's carried inbox.
func TestPairedReceiverRuleAfterAMove(t *testing.T) {
	m := movedPairedQuestion(t, olderChatReleases(t)[0])
	record, _ := m.record(t)
	check := func(name string, r *messageRecord, program, key, inbox string, want bool) {
		t.Helper()
		got, err := m.store.remoteReceiverCurrent(context.Background(), r, program, key, inbox)
		if err != nil || got != want {
			t.Fatalf("%s: %v %v, want %v", name, got, err, want)
		}
	}
	// The question from before the move, and so a reply to it across the move.
	check("carried inbox", record, m.installed, m.newKey, m.chats.Plan, true)
	// A program that never held the chat's inbox.
	stranger := *record
	stranger.Receiver = movedChatsSender(t)
	check("another program", &stranger, m.installed, m.newKey, m.chats.Plan, false)
	// A replaced file at the installed program's path with another key.
	replaced := *record
	replaced.Receiver = m.installed
	check("replaced file", &replaced, m.installed, m.newKey+"0", m.chats.Plan, false)
	check("current image", &replaced, m.installed, record.Actor.Remote.ReceiverKey, m.chats.Plan, true)
}
