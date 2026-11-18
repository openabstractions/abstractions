package main

import (
	"encoding/hex"
	"testing"

	"github.com/openabstractions/abstraction-identity/remote"
)

// A paired peer's admitted call is its sign of life: it closes the channel a
// dial to that peer waits on, and that peer's alone.
func TestPairedPeerCallIsItsSignOfLife(t *testing.T) {
	var s runtimePairingState
	peer, other := remote.Peer{Key: [32]byte{1}}, remote.Peer{Key: [32]byte{2}}
	waiting := s.peerAlive(hex.EncodeToString(peer.Key[:]))
	untouched := s.peerAlive(hex.EncodeToString(other.Key[:]))
	if s.peerAlive(hex.EncodeToString(peer.Key[:])) != waiting {
		t.Fatal("two dials to one peer wait on two signs of life")
	}
	select {
	case <-waiting:
		t.Fatal("the sign of life came before any call")
	default:
	}
	s.observeCall(peer)()
	select {
	case <-waiting:
	default:
		t.Fatal("the peer's call did not end the dial's pause")
	}
	select {
	case <-untouched:
		t.Fatal("one peer's call ended another peer's pause")
	default:
	}
	if next := s.peerAlive(hex.EncodeToString(peer.Key[:])); next == waiting {
		t.Fatal("a later dial waits on a sign of life already given")
	}
}
