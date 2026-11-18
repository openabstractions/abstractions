package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	rawcas "github.com/openabstractions/abstraction-cas/go"

	identity "github.com/openabstractions/abstraction-identity"
)

// revocationState is what the background check last learned of a signer.
type revocationState uint8

const (
	revocationUnknown revocationState = iota
	revocationGood
	revocationRevoked
)

// signerRevocationGap is the least time between two background fetches for
// one signer.
const signerRevocationGap = 10 * time.Minute

// signerRevocationBudget bounds one background fetch. It has no caller: it
// runs after the check that answered unknown has returned.
const signerRevocationBudget = 2 * time.Minute

// revocationAnswer is one background fetch's verdict for a held image.
type revocationAnswer struct {
	keys  identity.SignerKeys
	state revocationState
}

// signerRevocations runs the background revocation check. A verification
// whose cache-only revocation read answered unknown asks for one online
// check of its signer, keyed by the P-06 key and the issuer key. At most one
// runs per signer, at most once per signerRevocationGap, and only when a
// verification asks: no ticker runs and a failed fetch is not retried until
// the next ask.
type signerRevocations struct {
	mu      sync.Mutex
	signers map[identity.SignerKeys]*signerRevocation
	// fetch reads program's revocation online through a hold whose file key
	// must equal fileKey; tests replace it.
	fetch func(ctx context.Context, program, fileKey string) (revocationAnswer, error)
	now   func() time.Time
	// listeners hear every revoked answer, after identity records it.
	listeners []func()
	// caches are the agent image caches a revoked answer empties.
	caches map[*applicationAgentImages]struct{}
	// done, when set, hears each finished check; tests wait on it.
	done func(identity.SignerKeys)
	// network arms the operating system's network-change notice, which
	// calls changed; stop ends it. Nil arms nothing.
	network func(changed func()) (stop func(), err error)
	// stopNetwork ends the armed notice; nil while none is armed.
	stopNetwork func()
	// store is the file in the runtime's own state that keeps revoked
	// signers across restarts; "" keeps them in memory only.
	store string
	// life is the runtime's lifetime; each background check runs under it
	// for at most signerRevocationBudget. Nil starts no check: the signer
	// stays not checked.
	life context.Context
}

// runUnder makes life, the runtime's lifetime, bound every later check: a
// stopping runtime ends a check in flight, and its signer stays not checked.
func (r *signerRevocations) runUnder(life context.Context) {
	r.mu.Lock()
	r.life = life
	r.mu.Unlock()
}

type signerRevocation struct {
	inFlight bool
	last     time.Time
	state    revocationState
	revoked  []func()
	// program and fileKey name the image whose check answered unknown.
	program, fileKey string
}

// signerRevocationChecks is the runtime's one background revocation check.
var signerRevocationChecks = &signerRevocations{fetch: fetchSignerRevocation, now: time.Now, network: networkChangeNotice}

// onRevokedSigner adds f to the functions every revoked answer calls.
func (r *signerRevocations) onRevokedSigner(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listeners = append(r.listeners, f)
}

// watch adds cache to the agent image caches a revoked answer empties.
func (r *signerRevocations) watch(cache *applicationAgentImages) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.caches == nil {
		r.caches = map[*applicationAgentImages]struct{}{}
	}
	r.caches[cache] = struct{}{}
}

// state is the last background answer for keys.
func (r *signerRevocations) state(keys identity.SignerKeys) revocationState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.signers[keys]; s != nil {
		return s.state
	}
	return revocationUnknown
}

// unknown records an unknown revocation answer for the image program, whose
// file key is fileKey and whose signer is keys, and starts the background
// check when none runs and the last one is older than the gap. onRevoked
// runs when the check answers revoked. It reports whether a check started.
func (r *signerRevocations) unknown(program, fileKey string, keys identity.SignerKeys, onRevoked func()) bool {
	if keys.Publisher == "" || keys.Issuer == "" {
		return false
	}
	r.mu.Lock()
	if r.signers == nil {
		r.signers = map[identity.SignerKeys]*signerRevocation{}
	}
	s := r.signers[keys]
	if s == nil {
		s = &signerRevocation{}
		r.signers[keys] = s
	}
	if onRevoked != nil {
		s.revoked = append(s.revoked, onRevoked)
		if len(s.revoked) > 8 {
			s.revoked = s.revoked[len(s.revoked)-8:]
		}
	}
	if s.state == revocationUnknown {
		s.program, s.fileKey = program, fileKey
	}
	r.armNetworkLocked()
	now := r.now()
	if r.life == nil || s.state == revocationRevoked || s.inFlight || !s.last.IsZero() && now.Sub(s.last) < signerRevocationGap {
		r.mu.Unlock()
		return false
	}
	s.inFlight, s.last = true, now
	life := r.life
	r.mu.Unlock()
	go r.check(life, program, fileKey, keys)
	return true
}

func (r *signerRevocations) check(life context.Context, program, fileKey string, keys identity.SignerKeys) {
	ctx, cancel := context.WithTimeout(life, signerRevocationBudget)
	defer cancel()
	answer, err := r.fetch(ctx, program, fileKey)
	// An answer for another file or another signer never revokes or
	// clears this signer.
	if err != nil || answer.keys != keys {
		answer.state = revocationUnknown
	}
	r.mu.Lock()
	s := r.signers[keys]
	s.inFlight = false
	var notify []func()
	var caches []*applicationAgentImages
	if answer.state != revocationUnknown {
		s.state = answer.state
		if answer.state == revocationRevoked {
			notify = append(slices.Clone(r.listeners), s.revoked...)
			for c := range r.caches {
				caches = append(caches, c)
			}
		}
	}
	r.armNetworkLocked()
	r.mu.Unlock()
	if answer.state == revocationRevoked {
		r.saveRevoked()
		// identity now verifies the signer's signatures as invalid, so
		// they name no publisher and no maker anywhere.
		identity.RevokeSigner(keys)
	}
	// Every cached verdict is dropped, so each image of the signer is
	// judged again, as unsigned, at its next check.
	for _, c := range caches {
		c.forget()
	}
	if answer.state == revocationRevoked {
		slog.Warn("identity: a signer's certificate is revoked; its programs are judged as unsigned", "publisher", keys.Publisher, "issuer", keys.Issuer)
	}
	for _, f := range notify {
		f()
	}
	if r.done != nil {
		r.done(keys)
	}
}

// outstandingLocked lists the signers whose answer is still unknown, with
// the image each was last checked through.
func (r *signerRevocations) outstandingLocked() map[identity.SignerKeys]signerRevocation {
	out := map[identity.SignerKeys]signerRevocation{}
	for keys, s := range r.signers {
		if s.state == revocationUnknown && s.program != "" {
			out[keys] = signerRevocation{program: s.program, fileKey: s.fileKey}
		}
	}
	return out
}

// armNetworkLocked holds the network-change notice armed exactly while an
// unknown answer is outstanding.
func (r *signerRevocations) armNetworkLocked() {
	outstanding := len(r.outstandingLocked()) > 0
	switch {
	case outstanding && r.stopNetwork == nil && r.network != nil:
		stop, err := r.network(r.networkChanged)
		if err != nil {
			slog.Info("identity: the network-change notice could not be armed; a signer's revocation is checked again at its next verification", "error", err)
			return
		}
		r.stopNetwork = stop
	case !outstanding && r.stopNetwork != nil:
		stop := r.stopNetwork
		r.stopNetwork = nil
		go stop()
	}
}

// networkChanged starts the background check of every outstanding signer,
// within the per-signer gap.
func (r *signerRevocations) networkChanged() {
	r.mu.Lock()
	outstanding := r.outstandingLocked()
	r.mu.Unlock()
	for keys, s := range outstanding {
		r.unknown(s.program, s.fileKey, keys, nil)
	}
}

// keepIn makes path the file that keeps revoked signers, and loads it: each
// signer it names is revoked again at once, offline included. A missing
// file names nobody. An unreadable or malformed one is set aside with one
// log line; its signers then read as unknown, never good, and the next
// verification checks them again.
func (r *signerRevocations) keepIn(path string) {
	r.mu.Lock()
	r.store = path
	r.mu.Unlock()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var revoked []identity.SignerKeys
	if err == nil {
		revoked, err = parseRevokedSigners(data)
	}
	if err != nil {
		slog.Warn("identity: the kept revoked signers could not be read; they are checked again at their next verification", "file", path, "error", err)
		_ = os.Remove(path)
		return
	}
	r.mu.Lock()
	if r.signers == nil {
		r.signers = map[identity.SignerKeys]*signerRevocation{}
	}
	for _, keys := range revoked {
		r.signers[keys] = &signerRevocation{state: revocationRevoked}
	}
	r.mu.Unlock()
	for _, keys := range revoked {
		identity.RevokeSigner(keys)
	}
}

// parseRevokedSigners reads one "<P-06 key> <issuer key>" line per signer.
func parseRevokedSigners(data []byte) ([]identity.SignerKeys, error) {
	var out []identity.SignerKeys
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		publisher, issuer, ok := strings.Cut(line, " ")
		if !ok || publisher == "" || issuer == "" || strings.ContainsAny(issuer, " \r") {
			return nil, errors.New("a line is not a signer's two keys")
		}
		out = append(out, identity.SignerKeys{Publisher: publisher, Issuer: issuer})
	}
	return out, nil
}

// saveRevoked writes every revoked signer to the store through the
// atomic-file writer. A failed write is logged; the signers stay revoked in
// this process.
func (r *signerRevocations) saveRevoked() {
	r.mu.Lock()
	path := r.store
	var lines []string
	for keys, s := range r.signers {
		if s.state == revocationRevoked {
			lines = append(lines, keys.Publisher+" "+keys.Issuer+"\n")
		}
	}
	r.mu.Unlock()
	if path == "" {
		return
	}
	slices.Sort(lines)
	data := []byte(strings.Join(lines, ""))
	// The limit is the record's own size: a list of revoked signers has no
	// bound of its own.
	if err := rawcas.ReplaceLimit(path, int64(len(data))+1, data); err != nil {
		slog.Warn("identity: a revoked signer could not be kept across a restart", "file", path, "error", err)
	}
}
