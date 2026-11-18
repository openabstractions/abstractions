package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/remote"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// fencePairing is one runtime's state with an active pairing that offers this
// runtime's host to a peer, activated as the native consent activates it: the
// pairing rules applied and the observation of their permit stored as the
// pairing's minimum.
type fencePairing struct {
	options runtimeFlags
	peer    remote.Peer
	key     string
}

// fenceRights is the runtime's rights owner as one start composes it, with
// extra installation actions and account defaults beside the shipped ones.
func fenceRights(t *testing.T, options runtimeFlags, actions []string, defaults ...rights.AccountDefault) *runtimeRights {
	t.Helper()
	r, err := composeRights(options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(defaults) != 0 {
		if err := r.policy.ConfigureDefaults(r.owner, append(r.accountDefaults(), defaults...), defaultExcluded); err != nil {
			t.Fatal(err)
		}
	}
	o := host.Options{RightsActions: append([]string{remoteServeAction}, actions...)}
	if err := r.configure(&o, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

func pairFenceRuntime(t *testing.T) *fencePairing {
	t.Helper()
	options, _ := isolatedRuntime(t)
	return pairFenceRuntimeIn(t, options)
}

func pairFenceRuntimeIn(t *testing.T, options runtimeFlags) *fencePairing {
	t.Helper()
	ctx := t.Context()
	root, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	state, err := createRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	local, _, err := state.identity(ctx)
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
	peer := pairingStateAdmission(peerCert)
	keys := remote.PairKeys{Role: 2, LocalKey: sha256.Sum256(local.Leaf.RawSubjectPublicKeyInfo), PeerKey: peer.Key}
	initiator, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindOneHostInference, Offer: mwire.MachineScopeKindNone, BindingName: "machine-b"}, remote.PairKeys{Role: 1, LocalKey: keys.PeerKey, PeerKey: keys.LocalKey})
	if err != nil {
		t.Fatal(err)
	}
	responder, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindOneHostInference, OfferHost: "ollama", NormalServiceAddress: "127.0.0.1:9", BindingName: "machine-a"}, keys)
	if err != nil {
		t.Fatal(err)
	}
	transcript := sha256.Sum256([]byte("revision fence"))
	consent := &pairingConsent{Operation: "fixture", Question: "fixture", Scope: "fixture", Program: "fixture", TextHash: strings.Repeat("a", 64), ExpectedRights: "fixture",
		Role: 2, LocalKey: keys.LocalKey, PeerKey: keys.PeerKey, Transcript: transcript, Check: "123456", Initiator: initiator, Responder: responder, NativeYes: true, TransportComplete: true}
	_, agreed, _, err := pairingAgreement(consent.view())
	if err != nil {
		t.Fatal(err)
	}
	key := hex.EncodeToString(peer.Key[:])

	r := fenceRights(t, options, nil)
	for _, rule := range pairingPolicyRules(r.owner, key, agreed) {
		if err := r.policy.RegisterAction(rule.Action); err != nil {
			t.Fatal(err)
		}
		if err := r.policy.Set(rule.Subject, rule.Action, rule.Resource, true); err != nil {
			t.Fatal(err)
		}
	}
	activation, err := (&runtimePairing{rights: r}).pairingActivationRevision(ctx, key, consent.Question)
	r.close()
	if err != nil {
		t.Fatal(err)
	}
	revision, _, err := state.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.change(ctx, revision, func(d *pairingDocument) error {
		d.Peers[key] = pairingPeerRecord{Certificate: peerDER, Transcript: transcript, State: "active", ActivationKind: activation.Kind, RightsEffect: activation.Receipt,
			MinimumRevision: activation.Revision, BindingName: "machine-a", Consent: consent}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &fencePairing{options: options, peer: peer, key: key}
}

func (f *fencePairing) state(t *testing.T) *runtimePairingState {
	t.Helper()
	root, err := credentialsState(f.options)
	if err != nil {
		t.Fatal(err)
	}
	state, err := loadRuntimePairingState(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// revisionSequence is the commit number an observation names.
func revisionSequence(t *testing.T, observation string) int64 {
	t.Helper()
	parts := strings.Split(observation, ".")
	n, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if len(parts) != 4 || err != nil {
		t.Fatalf("observation %q", observation)
	}
	return n
}

// call is one incoming remote call's gate on the runtime r composes:
// the stored pairing minimum, then the remote decision.
func (f *fencePairing) call(t *testing.T, r *runtimeRights) rwire.DecisionOutcome {
	t.Helper()
	root, err := credentialsState(f.options)
	if err != nil {
		t.Fatal(err)
	}
	state, err := loadRuntimePairingState(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(peer remote.Peer) error { return state.admitContext(t.Context(), peer) }
	minimum, err := state.minimum(t.Context(), f.peer)
	if err != nil {
		t.Fatal(err)
	}
	return r.decideRemote(t.Context(), f.peer, admit, remoteServeAction, "account", minimum).Outcome
}

// A pairing made before an update that adds an installation action serves
// after it, with no new pairing.
func TestPairingSurvivesActionCatalogueUpdate(t *testing.T) {
	f := pairFenceRuntime(t)
	r := fenceRights(t, f.options, []string{"abstraction.update-fixture/added"})
	defer r.close()
	if got := f.call(t, r); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("a remote call after an update that added an action: %s", got)
	}
}

// A pairing made before an update that changes a default serves after it.
func TestPairingSurvivesDefaultsUpdate(t *testing.T) {
	f := pairFenceRuntime(t)
	added := rights.AccountDefault{Name: "update-fixture", Action: remoteServeAction, Resource: "update-fixture", Off: true}
	r := fenceRights(t, f.options, nil, added)
	defer r.close()
	if got := f.call(t, r); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("a remote call after an update that changed a default: %s", got)
	}
}

// A rights file restored from before the pairing's activation is older than
// its minimum and answers unavailable.
func TestPairingMinimumRefusedOnRestoredOlderFile(t *testing.T) {
	options, _ := isolatedRuntime(t)
	rightsFile := filepath.Join(options.stateDir, "rights", "decisions.json")
	r := fenceRights(t, options, nil)
	r.close()
	older, err := os.ReadFile(rightsFile)
	if err != nil {
		t.Fatal(err)
	}
	f := pairFenceRuntimeIn(t, options)
	if err := os.WriteFile(rightsFile, older, 0o600); err != nil {
		t.Fatal(err)
	}
	r = fenceRights(t, f.options, nil)
	defer r.close()
	if got := f.call(t, r); got != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a restored older rights file: %s", got)
	}
}

// A new rights file, such as after a factory reset, is another epoch and
// answers unavailable.
func TestPairingMinimumRefusedOnNewEpoch(t *testing.T) {
	f := pairFenceRuntime(t)
	if err := os.Remove(filepath.Join(f.options.stateDir, "rights", "decisions.json")); err != nil {
		t.Fatal(err)
	}
	r := fenceRights(t, f.options, nil)
	defer r.close()
	if err := r.policy.RegisterAction(remoteServeAction); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: "remote:" + f.key}
	if err := r.policy.Set(subject, remoteServeAction, "account", true); err != nil {
		t.Fatal(err)
	}
	// The new file's commits pass the minimum's, so only its epoch refuses it.
	_, peers := pairingStateRead(t, f.state(t))
	minimum := peers[f.key].MinimumRevision
	for revisionSequence(t, r.policy.DecideForAtLeastRevisionContext(t.Context(), subject, remoteServeAction, "account", "").ObservedRevision) <= revisionSequence(t, minimum) {
		if err := r.policy.Set(subject, remoteServeAction, "update-fixture", false); err != nil {
			t.Fatal(err)
		}
		if err := r.policy.Revoke(subject, remoteServeAction, "update-fixture"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.call(t, r); got != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a new rights file: %s", got)
	}
}

// A permit revoked after an update refuses the next remote call.
func TestRevokeAfterUpdateRefuses(t *testing.T) {
	f := pairFenceRuntime(t)
	r := fenceRights(t, f.options, []string{"abstraction.update-fixture/added"})
	defer r.close()
	if err := r.policy.Revoke(rwire.Subject{Account: r.owner, Program: "remote:" + f.key}, remoteServeAction, "account"); err != nil {
		t.Fatal(err)
	}
	if got := f.call(t, r); got == rwire.DecisionOutcomePermitted || got == rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a revoked permit after an update: %s", got)
	}
}
