package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	"github.com/openabstractions/abstraction-identity/remote"
)

// pairingLegacyCertificate is the certificate 0.9.0 wrote: one year of dates.
func pairingLegacyCertificate(t *testing.T, key ed25519.PrivateKey, start time.Time) []byte {
	t.Helper()
	template := &x509.Certificate{SerialNumber: big.NewInt(start.UnixNano()), Subject: pkix.Name{CommonName: "OA runtime"}, DNSNames: []string{"oa-runtime"}, NotBefore: start.Add(-5 * time.Minute), NotAfter: start.Add(365 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

type expiryNode struct {
	state    *runtimePairingState
	cert     *x509.Certificate
	key      string
	listener net.Listener
}

// pairingExpiryPair makes two consented, active peers whose own certificates
// are the one-year certificates 0.9.0 wrote, each holding the other's.
func pairingExpiryPair(t *testing.T, start time.Time) [2]*expiryNode {
	t.Helper()
	var nodes [2]*expiryNode
	var keys [2][32]byte
	for i := range nodes {
		s := pairingStateFixture(t)
		rev, _ := pairingStateRead(t, s)
		if _, err := s.change(t.Context(), rev, func(d *pairingDocument) error {
			own, err := pairingIdentity(*d)
			if err != nil {
				return err
			}
			d.Certificate = pairingLegacyCertificate(t, own.PrivateKey.(ed25519.PrivateKey), start)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		identity, _, err := s.identity(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		keys[i] = sha256.Sum256(identity.Leaf.RawSubjectPublicKeyInfo)
		nodes[i] = &expiryNode{state: s, cert: identity.Leaf, key: hex.EncodeToString(keys[i][:]), listener: listener}
	}
	var proposals [2][]byte
	for i := range proposals {
		var err error
		proposals[i], err = preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindOneHostInference, Offer: mwire.MachineScopeKindOneHostInference, OfferHost: "owned", NormalServiceAddress: nodes[i].listener.Addr().String(), BindingName: "paired"}, remote.PairKeys{Role: byte(i + 1), LocalKey: keys[i], PeerKey: keys[1-i]})
		if err != nil {
			t.Fatal(err)
		}
	}
	transcript := sha256.Sum256([]byte("pairing expiry fixture"))
	for i, n := range nodes {
		other := nodes[1-i]
		consent := &pairingConsent{Operation: "fixture", Question: "fixture", Scope: "fixture", Program: "fixture", TextHash: strings.Repeat("a", 64), ExpectedRights: "fixture", Role: byte(i + 1), LocalKey: keys[i], PeerKey: keys[1-i], Transcript: transcript, Check: "123456", Initiator: proposals[0], Responder: proposals[1], NativeYes: true, TransportComplete: true}
		rev, _ := pairingStateRead(t, n.state)
		if _, err := n.state.change(t.Context(), rev, func(d *pairingDocument) error {
			d.Peers[other.key] = pairingPeerRecord{Certificate: other.cert.Raw, Transcript: transcript, State: "active", ActivationKind: "rights_applied", RightsEffect: "fixture", MinimumRevision: "fixture", BindingName: "paired", PeerServiceAddress: other.listener.Addr().String(), Consent: consent}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return nodes
}

func pairingReload(t *testing.T, s *runtimePairingState) (*runtimePairingState, error) {
	t.Helper()
	return loadRuntimePairingState(t.Context(), filepath.Dir(s.root))
}

// pairingServe runs the receiving side as runtime_pairing.go starts it.
func pairingServe(t *testing.T, ctx context.Context, s *runtimePairingState, identity tls.Certificate, listener net.Listener) {
	t.Helper()
	deadline, _ := ctx.Deadline()
	budget := time.Until(deadline)
	server := remote.Server{TLS: &tls.Config{Certificates: []tls.Certificate{identity}, ClientCAs: x509.NewCertPool()}, KeyPinned: true, AdmitContext: s.admitContext, Timeout: budget, HandshakeTimeout: budget,
		Handler: func(_ context.Context, _ remote.Peer, frame []byte) ([]byte, error) {
			return append([]byte("paired:"), frame...), nil
		}}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	t.Cleanup(func() { listener.Close(); <-done })
}

// pairingDialAdmission admits only the dialed key, as the production senders do.
func pairingDialAdmission(s *runtimePairingState, key string) func(context.Context, remote.Peer) error {
	return func(ctx context.Context, peer remote.Peer) error {
		if hex.EncodeToString(peer.Key[:]) != key {
			return remote.ErrTrust
		}
		return s.admitContext(ctx, peer)
	}
}

// pairingCall dials key as the production senders do.
func pairingCall(t *testing.T, ctx context.Context, s *runtimePairingState, key string, identity *tls.Certificate) error {
	t.Helper()
	config, address, err := s.outgoingTLS(ctx, key)
	if err != nil {
		return err
	}
	if identity != nil {
		config.Certificates = []tls.Certificate{*identity}
	}
	deadline, _ := ctx.Deadline()
	client, err := (remote.Dialer{TLS: config, KeyPinned: true, Timeout: time.Until(deadline), MaxFrame: 1024, AdmitContext: pairingDialAdmission(s, key)}).Client(address)
	if err != nil {
		return err
	}
	got, err := client.WithContext(ctx).ExchangeFrame([]byte("q"))
	if err == nil && string(got) != "paired:q" {
		t.Fatalf("reply %q", got)
	}
	return err
}

func TestPairingKeepsWorkingPastCertificateEnd(t *testing.T) {
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	start := time.Now()
	t.Cleanup(func() { pairingClock = time.Now })
	pairingClock = func() time.Time { return start }
	nodes := pairingExpiryPair(t, start)
	legacy := [2][]byte{nodes[0].cert.Raw, nodes[1].cert.Raw}

	// Inside its dates a 0.9.0 certificate stays byte for byte: a 0.9.0 peer
	// admits only the exact certificate it stored.
	for i, n := range nodes {
		reloaded, err := pairingReload(t, n.state)
		if err != nil {
			t.Fatal(err)
		}
		own, _, err := reloaded.identity(ctx)
		if err != nil || !bytes.Equal(own.Leaf.Raw, legacy[i]) {
			t.Fatalf("own certificate changed inside its dates: %v", err)
		}
	}

	// One side updated, the other on 0.9.0: the 0.9.0 receiver verifies the
	// updated caller's certificate against its stored copy.
	bIdentity, _, err := nodes[1].state.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(nodes[0].cert)
	deadline, _ := ctx.Deadline()
	legacyServer := remote.Server{TLS: &tls.Config{Certificates: []tls.Certificate{bIdentity}, ClientCAs: roots}, AdmitContext: nodes[1].state.admitContext, Timeout: time.Until(deadline), HandshakeTimeout: time.Until(deadline),
		Handler: func(_ context.Context, _ remote.Peer, frame []byte) ([]byte, error) {
			return append([]byte("paired:"), frame...), nil
		}}
	legacyCtx, stopLegacy := context.WithCancel(ctx)
	legacyDone := make(chan error, 1)
	go func() { legacyDone <- legacyServer.Serve(legacyCtx, nodes[1].listener) }()
	if err := pairingCall(t, ctx, nodes[0].state, nodes[1].key, nil); err != nil {
		t.Fatalf("updated caller to a 0.9.0 receiver: %v", err)
	}
	stopLegacy()
	<-legacyDone

	// A year and more later both sides are on this release. Each renews its
	// own certificate with the same key and admits the other by its pinned
	// key, although each still stores the other's expired certificate.
	pairingClock = func() time.Time { return start.Add(400 * 24 * time.Hour) }
	var renewed [2]*runtimePairingState
	for i, n := range nodes {
		renewed[i], err = pairingReload(t, n.state)
		if err != nil {
			t.Fatalf("load after the certificate end: %v", err)
		}
		own, _, err := renewed[i].identity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(own.Leaf.Raw, legacy[i]) || pairingKey(own.Leaf) != n.key || !own.Leaf.NotAfter.Equal(pairingNoExpiry) || !own.Leaf.NotBefore.Equal(n.cert.NotBefore) {
			t.Fatalf("renewal: key %s dates %v..%v", pairingKey(own.Leaf), own.Leaf.NotBefore, own.Leaf.NotAfter)
		}
	}
	serverIdentity, _, err := renewed[0].identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pairingServe(t, ctx, renewed[0], serverIdentity, nodes[0].listener)
	if err := pairingCall(t, ctx, renewed[1], nodes[0].key, nil); err != nil {
		t.Fatalf("paired call after the certificate end: %v", err)
	}

	// A different key under the same certificate name is refused both ways.
	impostor := pairingStateFixture(t)
	impostorIdentity, _, err := impostor.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if impostorIdentity.Leaf.Subject.CommonName != serverIdentity.Leaf.Subject.CommonName {
		t.Fatal("impostor fixture must share the certificate name")
	}
	if err := pairingCall(t, ctx, renewed[1], nodes[0].key, &impostorIdentity); err == nil {
		t.Fatal("caller with an unpinned key was admitted")
	}
	impostorListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pairingServe(t, ctx, renewed[1], impostorIdentity, impostorListener)
	config, _, err := renewed[0].outgoingTLS(ctx, nodes[1].key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := (remote.Dialer{TLS: config, KeyPinned: true, Timeout: time.Until(deadline), MaxFrame: 1024, AdmitContext: pairingDialAdmission(renewed[0], nodes[1].key)}).Client(impostorListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.WithContext(ctx).ExchangeFrame([]byte("q")); err == nil {
		t.Fatal("receiver with an unpinned key was admitted")
	}

	// A damaged file is refused on load as before; renewal never runs on it.
	if err := os.WriteFile(renewed[0].path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pairingReload(t, renewed[0]); err == nil {
		t.Fatal("damaged pairing file loaded")
	}
}
