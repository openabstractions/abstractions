package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	askbook "github.com/openabstractions/abstraction-asks/go"
	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// reachPairing is a pairing state holding one active peer "machine-b" that
// offers its models to this computer, with RunModels as given, and the
// runtime pairing owner reading it.
func reachPairing(t *testing.T, ctx context.Context, runModels string) (*runtimePairing, *router.Host, string) {
	t.Helper()
	state := pairingStateFixture(t)
	localTLS, _, err := state.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	localCert, err := x509.ParseCertificate(localTLS.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	_, peerDER, err := newPairingIdentity()
	if err != nil {
		t.Fatal(err)
	}
	peerCert, err := x509.ParseCertificate(peerDER)
	if err != nil {
		t.Fatal(err)
	}
	keys := remote.PairKeys{Role: 1, LocalKey: sha256.Sum256(localCert.RawSubjectPublicKeyInfo), PeerKey: sha256.Sum256(peerCert.RawSubjectPublicKeyInfo)}
	initiator, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindOneHostInference, Offer: mwire.MachineScopeKindNone, BindingName: "machine-b"}, keys)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindOneHostInference, OfferHost: "owned", NormalServiceAddress: "127.0.0.1:9", BindingName: "machine-a"}, remote.PairKeys{Role: 2, LocalKey: keys.PeerKey, PeerKey: keys.LocalKey})
	if err != nil {
		t.Fatal(err)
	}
	transcript := sha256.Sum256([]byte("paired reach fixture"))
	consent := &pairingConsent{Operation: "fixture", Question: "fixture", Scope: "fixture", Program: "fixture", TextHash: strings.Repeat("a", 64), ExpectedRights: "fixture", Role: 1, LocalKey: keys.LocalKey, PeerKey: keys.PeerKey, Transcript: transcript, Check: "123456", Initiator: initiator, Responder: responder, NativeYes: true, TransportComplete: true}
	key := hex.EncodeToString(keys.PeerKey[:])
	revision, _ := pairingStateRead(t, state)
	if _, err = state.change(ctx, revision, func(d *pairingDocument) error {
		d.Peers[key] = pairingPeerRecord{Certificate: peerDER, Transcript: transcript, State: "active", ActivationKind: "native_no_grant", BindingName: "machine-b", PeerServiceAddress: "127.0.0.1:9", Consent: consent, RunModels: runModels}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rights := testRights(t, t.TempDir())
	asks, _ := firstUseBook(t)
	asks.rights = rights
	p := &runtimePairing{ctx: ctx, state: state, rights: rights, asks: asks, report: func(err error) { t.Log(err) }}
	host := &router.Host{Name: "machine-b", Wire: router.WireRemote, BindingID: "paired:" + key + ":" + hex.EncodeToString(transcript[:])}
	return p, host, key
}

// A pairing made before 0.9.1 reads unasked, asks once at the first request
// that would go there, and records the answer on the pairing.
func TestAnOlderPairingAsksOnceToRunModelsThere(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	p, host, key := reachPairing(t, ctx, "")
	if got := p.pairedReach(ctx, host, false); got != inference.PairedUnasked {
		t.Fatalf("unasked pairing read %v", got)
	}
	answered := make(chan inference.PairedConsent, 1)
	go func() { answered <- p.pairedReach(ctx, host, true) }()
	question := waitRunModelsQuestion(t, ctx, p)
	if _, outcome, err := p.asks.book.AnswerApplication(question, "allow"); err != nil || outcome != "answered" {
		t.Fatalf("answer: %s %v", outcome, err)
	}
	if got := <-answered; got != inference.PairedAllowed {
		t.Fatalf("allowed read %v", got)
	}
	if _, peers, err := p.state.snapshot(ctx); err != nil || peers[key].RunModels != pairingRunModelsAllowed {
		t.Fatalf("recorded %q %v", peers[key].RunModels, err)
	}
}

func waitRunModelsQuestion(t *testing.T, ctx context.Context, p *runtimePairing) string {
	t.Helper()
	for ctx.Err() == nil {
		history, _, err := p.asks.book.ApplicationHistoryScoped()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range history {
			if r.Record.Key == askbook.PairedRunModelsKey && r.Record.Pending() {
				return r.Record.ID
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no run-models question")
	return ""
}

// A pairing whose person answered Don't Allow builds no router host, so no
// request reaches it, hosted-allowed@1 and hosted selections included.
func TestARefusedPairingServesNoRequestFromHere(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	none := func() ([]providerFile, string, error) { return nil, "", nil }
	for answer, want := range map[string]int{pairingRunModelsAllowed: 1, pairingRunModelsRefused: 0} {
		p, _, _ := reachPairing(t, ctx, answer)
		hosts, err := p.pairedHostsView(ctx, none)
		if err != nil || len(hosts) != want {
			t.Fatalf("%s pairing: %d hosts, %v", answer, len(hosts), err)
		}
	}
}
