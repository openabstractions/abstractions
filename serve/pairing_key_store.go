package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
)

// pairingKeyItem is the stored item name of this PC's pairing private
// key in the account's secure store. Only the runtime reads it; the holder's
// records and listings never name it.
const pairingKeyItem = "runtime.pairing.key"

// pairingKeyStore is the account's secure store as the runtime keeps its
// pairing key there, one item per revision.
type pairingKeyStore interface {
	put(ctx context.Context, revision string, key []byte) error
	get(ctx context.Context, revision string) ([]byte, error)
	delete(ctx context.Context, revision string) error
}

type pairingKeyStoreRef struct {
	store pairingKeyStore
	// previous opens the account's other secure stores a store choice may
	// have left the item in; nil when there are none.
	previous func() []pairingKeyStore
}

// pairingKeyStores holds, per runtime state folder, the secure store the
// credentials composition of that runtime opened. A folder without an entry
// has none.
var pairingKeyStores sync.Map // cleaned state folder -> *pairingKeyStoreRef

func pairingKeyStoreRefOf(stateRoot string) *pairingKeyStoreRef {
	if ref, ok := pairingKeyStores.Load(filepath.Clean(stateRoot)); ok {
		return ref.(*pairingKeyStoreRef)
	}
	return nil
}

// setPairingKeyStore names the secure store of the runtime whose state
// folder is stateRoot.
func setPairingKeyStore(stateRoot string, ref *pairingKeyStoreRef) {
	pairingKeyStores.Store(filepath.Clean(stateRoot), ref)
}

// dropPairingKeyStore forgets ref for stateRoot when it is still the one named.
func dropPairingKeyStore(stateRoot string, ref *pairingKeyStoreRef) {
	pairingKeyStores.CompareAndDelete(filepath.Clean(stateRoot), ref)
}

func currentPairingKeyStore(stateRoot string) pairingKeyStore {
	if ref := pairingKeyStoreRefOf(stateRoot); ref != nil {
		return ref.store
	}
	return nil
}

func previousPairingKeyStores(stateRoot string) func() []pairingKeyStore {
	return func() []pairingKeyStore {
		if ref := pairingKeyStoreRefOf(stateRoot); ref != nil && ref.previous != nil {
			return ref.previous()
		}
		return nil
	}
}

// pairingKeyPrefix is the store key prefix of the pairing key items: inside
// the account's namespace, where a factory reset enumerates the account's
// items, and outside every record's name.
func pairingKeyPrefix(namespace, owner string) string {
	return namespace + "/" + owner + "/~runtime/" + pairingKeyItem + "/"
}

// fetchStoredKey reads the item at revision from the current store. An item
// a store choice left in the account's other store moves into the current
// one: written, read back, then deleted there.
// others opens those other stores; nil looks at none.
func fetchStoredKey(ctx context.Context, store pairingKeyStore, revision string, others func() []pairingKeyStore) ([]byte, error) {
	if store == nil {
		return nil, errPairingState
	}
	key, err := store.get(ctx, revision)
	if err == nil || !errors.Is(err, credentials.ErrNotFound) || others == nil {
		return key, err
	}
	for _, other := range others() {
		found, otherErr := other.get(ctx, revision)
		if otherErr != nil {
			continue
		}
		if err := store.put(ctx, revision, found); err != nil {
			return nil, err
		}
		back, err := store.get(ctx, revision)
		if err != nil || !bytes.Equal(back, found) {
			return nil, errPairingState
		}
		if err := other.delete(ctx, revision); err != nil {
			slog.Warn("pairing key copy left in the previous secure store", "error", err)
		}
		slog.Info("pairing key moved with the store choice", "item", pairingKeyItem)
		return found, nil
	}
	return nil, err
}

// keyReference reads the stored item a state names.
func keyReference(data []byte) (item, revision string) {
	var ref struct {
		Key         string `json:"key"`
		KeyRevision string `json:"key_revision"`
	}
	if json.Unmarshal(data, &ref) != nil {
		return "", ""
	}
	return ref.Key, ref.KeyRevision
}

// storedKeyRetry is how long pairing reads wait before they ask a locked or
// unreachable secure store again.
const storedKeyRetry = 5 * time.Second

// ensureStoredKey reads the key a state names once the secure store holds it
// readable. A store that is locked or out of reach leaves the key unread;
// a read of the state after storedKeyRetry tries again. The account's other
// stores are looked at once per start. The caller holds s.mu or owns s
// alone.
func (s *runtimePairingState) ensureStoredKey(ctx context.Context, data []byte) {
	if len(s.storedKey) != 0 {
		return
	}
	item, revision := keyReference(data)
	if item == "" {
		return
	}
	now := time.Now()
	if now.Before(s.keyRetryAt) {
		return
	}
	var others func() []pairingKeyStore
	if !s.otherStoresSeen {
		s.otherStoresSeen = true
		others = previousPairingKeyStores(filepath.Dir(s.root))
	}
	key, err := fetchStoredKey(ctx, currentPairingKeyStore(filepath.Dir(s.root)), revision, others)
	if err != nil {
		s.keyRetryAt = now.Add(storedKeyRetry)
		if !s.keyWaitLogged {
			s.keyWaitLogged = true
			slog.Warn("pairing waits for the secure store: the pairing key is not readable yet", "error", err)
		}
		return
	}
	s.storedKey, s.keyRetryAt = key, time.Time{}
}

// dropForgottenKeys deletes from store the items of keys the state no longer
// uses, then removes their names from the state. An item the store does not
// delete now keeps its name for the next start.
func (s *runtimePairingState) dropForgottenKeys(ctx context.Context, store pairingKeyStore, d pairingDocument) {
	if store == nil || len(d.ForgottenKeyRevisions) == 0 {
		return
	}
	var deleted []string
	for _, revision := range d.ForgottenKeyRevisions {
		if revision == d.KeyRevision { // the key in use stays, whatever the list says
			continue
		}
		if err := store.delete(ctx, revision); err != nil && !errors.Is(err, credentials.ErrNotFound) {
			slog.Warn("pairing key item not deleted yet: the secure store is not open", "error", err)
			continue
		}
		deleted = append(deleted, revision)
	}
	if len(deleted) == 0 {
		return
	}
	if _, err := s.change(ctx, d.Revision, func(doc *pairingDocument) error {
		doc.ForgottenKeyRevisions = slices.DeleteFunc(doc.ForgottenKeyRevisions, func(r string) bool { return slices.Contains(deleted, r) })
		return nil
	}); err != nil {
		slog.Warn("deleted pairing key items stay named in the pairing state", "error", err)
	}
}

// backendPairingKeys keeps the pairing key in the credentials holder's
// platform backend under a runtime-owned key outside every record's name.
type backendPairingKeys struct {
	backend credentials.Backend
	prefix  string
}

func (b backendPairingKeys) put(ctx context.Context, revision string, key []byte) error {
	if c, ok := b.backend.(credentials.ContextBackend); ok {
		return c.PutContext(ctx, b.prefix+revision, key)
	}
	return b.backend.Put(b.prefix+revision, key)
}

func (b backendPairingKeys) get(ctx context.Context, revision string) ([]byte, error) {
	if c, ok := b.backend.(credentials.ContextBackend); ok {
		return c.GetContext(ctx, b.prefix+revision)
	}
	return b.backend.Get(b.prefix + revision)
}

func (b backendPairingKeys) delete(ctx context.Context, revision string) error {
	if c, ok := b.backend.(credentials.ContextBackend); ok {
		return c.DeleteContext(ctx, b.prefix+revision)
	}
	return b.backend.Delete(b.prefix + revision)
}

// moveKeyIntoStore moves a pairing key the state still holds into the
// secure store: it writes the item, reads it back, then rewrites the state
// with the item's name and revision. Every step that fails leaves the
// pairing as it was and writes one log line.
func (s *runtimePairingState) moveKeyIntoStore(ctx context.Context, store pairingKeyStore) {
	if err := s.acquire(ctx, nil); err != nil {
		slog.Warn("pairing key stays in the pairing state: the state is busy", "error", err)
		return
	}
	d, _, err := s.read(ctx)
	s.mu.Unlock()
	if err != nil {
		return
	}
	if len(d.ForgottenKeyRevisions) != 0 {
		s.dropForgottenKeys(ctx, store, d)
		if d.Revision = s.currentRevision(ctx, d.Revision); d.Key != "" {
			return
		}
	}
	if d.Key != "" {
		return
	}
	if store == nil {
		slog.Info("pairing key stays in the private pairing state: this account has no secure store")
		return
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return
	}
	revision := hex.EncodeToString(raw[:])
	key := slices.Clone(d.PrivateKey)
	if err := store.put(ctx, revision, key); err != nil {
		slog.Warn("pairing key stays in the private pairing state: the secure store could not be reached", "error", err)
		return
	}
	back, err := store.get(ctx, revision)
	if err != nil || !bytes.Equal(back, key) {
		slog.Warn("pairing key stays in the private pairing state: the secure store did not read it back", "error", err)
		//unchecked: the item is unreferenced; the state keeps the key
		_ = store.delete(ctx, revision)
		return
	}
	if _, err := s.change(ctx, d.Revision, func(doc *pairingDocument) error {
		doc.Key, doc.KeyRevision = pairingKeyItem, revision
		s.storedKey = key
		return nil
	}); err != nil {
		if s.acquire(ctx, nil) == nil {
			s.storedKey = nil
			s.mu.Unlock()
		}
		slog.Warn("pairing key stays in the private pairing state: the state could not be rewritten", "error", err)
		//unchecked: the state still holds the key and names no item
		_ = store.delete(ctx, revision)
		return
	}
	slog.Info("pairing key moved into the secure store", "item", pairingKeyItem)
}

// currentRevision is the state's revision now, or fallback when the state
// cannot be read.
func (s *runtimePairingState) currentRevision(ctx context.Context, fallback uint64) uint64 {
	if err := s.acquire(ctx, nil); err != nil {
		return fallback
	}
	defer s.mu.Unlock()
	d, _, err := s.read(ctx)
	if err != nil {
		return fallback
	}
	return d.Revision
}

// otherLinuxPairingStores opens, on Linux, the account's stores other than
// current: the file store and the Secret Service a changed store choice may
// have left the pairing key in.
func otherLinuxPairingStores(dir, current, prefix string) func() []pairingKeyStore {
	if runtime.GOOS != "linux" {
		return nil
	}
	return func() []pairingKeyStore {
		var stores []pairingKeyStore
		if current != credentials.StoreFile {
			if b, err := credentials.NewFileBackend(filepath.Join(dir, "items")); err == nil {
				stores = append(stores, backendPairingKeys{backend: b, prefix: prefix})
			}
		}
		if current != credentials.StoreSecretService {
			if b, err := credentials.NewSecretService(""); err == nil {
				stores = append(stores, backendPairingKeys{backend: b, prefix: prefix})
			}
		}
		return stores
	}
}
