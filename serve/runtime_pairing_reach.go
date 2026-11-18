package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// pairedPeerOf reads the active pairing a paired host was built from: its
// binding "paired:<key>:<transcript>" (pairedHosts) names both.
func (p *runtimePairing) pairedPeerOf(ctx context.Context, host *router.Host) (string, pairingPeerRecord, bool) {
	if host == nil || host.Wire != router.WireRemote {
		return "", pairingPeerRecord{}, false
	}
	rest, ok := strings.CutPrefix(host.BindingID, "paired:")
	key, transcript, cut := strings.Cut(rest, ":")
	if !ok || !cut {
		return "", pairingPeerRecord{}, false
	}
	d, err := p.state.snapshotWaiting(ctx)
	if err != nil {
		return "", pairingPeerRecord{}, false
	}
	peer, ok := d.Peers[key]
	if !ok || peer.State != "active" || hex.EncodeToString(peer.Transcript[:]) != transcript {
		return "", pairingPeerRecord{}, false
	}
	return key, peer, true
}

// pairedReach answers for one paired runtime: the answer
// recorded on its pairing, or, for a pairing made before 0.9.1 and when ask
// is true, the person's answer to one question, recorded on the pairing.
// A pairing that cannot be read serves nothing.
func (p *runtimePairing) pairedReach(ctx context.Context, host *router.Host, ask bool) inference.PairedConsent {
	key, peer, ok := p.pairedPeerOf(ctx, host)
	if !ok {
		return inference.PairedRefused
	}
	switch peer.RunModels {
	case pairingRunModelsAllowed:
		return inference.PairedAllowed
	case pairingRunModelsRefused:
		return inference.PairedRefused
	}
	if !ask {
		return inference.PairedUnasked
	}
	allowed, err := p.askRunModels(ctx, key, peer)
	if err != nil {
		p.report(err)
		return inference.PairedRefused
	}
	answer := pairingRunModelsRefused
	if allowed {
		answer = pairingRunModelsAllowed
	}
	if err := p.recordRunModels(ctx, key, peer, answer); err != nil {
		p.report(err)
	} else if !allowed && p.services != nil {
		// The router drops the refused machine's host (pairedHostsView).
		if err := p.services.providers.pairedChanged(); err != nil {
			p.report(err)
		}
	}
	if allowed {
		return inference.PairedAllowed
	}
	return inference.PairedRefused
}

// askRunModels asks "Run models on <machine> too?" once per pairing and
// waits for the answer within ctx.
func (p *runtimePairing) askRunModels(ctx context.Context, key string, peer pairingPeerRecord) (bool, error) {
	name := peer.BindingName
	if name == "" {
		name = peer.Label
	}
	sum := sha256.Sum256([]byte(key + ":" + hex.EncodeToString(peer.Transcript[:])))
	request := "run-models:" + hex.EncodeToString(sum[:16])
	record, outcome, err := p.asks.book.AskApplicationAs(p.asks.scope, p.rights.self().Program, request, asks.PairedRunModelsKey,
		map[string]string{"machine": name}, listen.Seen{Why: "first request for a paired machine from a pairing made before 0.9.1"}, asks.Publisher{})
	if err != nil {
		return false, err
	}
	if outcome != "pending" && outcome != "answered" && outcome != "replay" {
		return false, errors.New("pairing: run-models question " + outcome)
	}
	decided, stop := p.asks.book.ObserveQuestionWait(record.ID)
	defer stop()
	if current, found := p.asks.book.Get(record.ID); found && !current.Pending() {
		return current.Yes, nil
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-decided:
	}
	current, found := p.asks.book.Get(record.ID)
	if !found || current.Pending() {
		return false, errors.New("pairing: run-models question withdrawn")
	}
	return current.Yes, nil
}

// recordRunModels writes the answer on the pairing it was asked for.
func (p *runtimePairing) recordRunModels(ctx context.Context, key string, asked pairingPeerRecord, answer string) error {
	d, err := p.state.snapshotWaiting(ctx)
	if err != nil {
		return err
	}
	_, err = p.state.change(ctx, d.Revision, func(d *pairingDocument) error {
		peer, ok := d.Peers[key]
		if !ok || peer.State != "active" || peer.Transcript != asked.Transcript {
			return errPairingState
		}
		peer.RunModels = answer
		d.Peers[key] = peer
		return nil
	})
	return err
}
