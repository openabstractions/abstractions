package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
)

// memoryPairingKeys is a secure store held in memory.
type memoryPairingKeys struct {
	mu     sync.Mutex
	items  map[string][]byte
	locked bool
}

func (m *memoryPairingKeys) put(_ context.Context, revision string, key []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[revision] = bytes.Clone(key)
	return nil
}

func (m *memoryPairingKeys) get(_ context.Context, revision string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return nil, errors.New("the secure store is locked")
	}
	key, ok := m.items[revision]
	if !ok {
		return nil, credentials.ErrNotFound
	}
	return bytes.Clone(key), nil
}

func (m *memoryPairingKeys) delete(_ context.Context, revision string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return errors.New("the secure store is locked")
	}
	delete(m.items, revision)
	return nil
}

// A pairing state written by the previous preview holds its private key. The
// first start moves the key into the secure store and keeps a reference;
// the computer keeps the same pairing key across that start and the next.
func TestPairingKeyMovesIntoTheSecureStore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	old, err := createRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	before, _, err := old.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, pairingStateFile)
	if data, _ := os.ReadFile(path); !bytes.Contains(data, []byte(`"private_key"`)) {
		t.Fatal("the previous preview's state holds no key")
	}
	store := &memoryPairingKeys{items: map[string][]byte{}}
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: store})
	for start := range 2 {
		state, err := loadRuntimePairingState(ctx, root)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(`"private_key"`)) || !bytes.Contains(data, []byte(`"key":"`+pairingKeyItem+`"`)) {
			t.Fatalf("start %d: the state reads %s", start, data)
		}
		if len(store.items) != 1 {
			t.Fatalf("start %d: the secure store holds %d items", start, len(store.items))
		}
		after, _, err := state.identity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if pairingKey(after.Leaf) != pairingKey(before.Leaf) {
			t.Fatalf("start %d: the pairing key changed", start)
		}
	}
}

// The pairing key follows a changed store choice into the store now chosen,
// and a store that is locked at a start leaves pairing waiting until it
// opens, with the same key.
func TestPairingKeyFollowsTheStoreChoiceAndWaitsForTheStore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := createRuntimePairingState(ctx, root); err != nil {
		t.Fatal(err)
	}
	first := &memoryPairingKeys{items: map[string][]byte{}}
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: first})
	state, err := loadRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	before, _, err := state.identity(ctx)
	if err != nil || len(first.items) != 1 {
		t.Fatalf("the key did not move into the first store: %v %d", err, len(first.items))
	}

	chosen := &memoryPairingKeys{items: map[string][]byte{}}
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: chosen, previous: func() []pairingKeyStore { return []pairingKeyStore{first} }})
	state, err = loadRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatalf("start after the store choice changed: %v", err)
	}
	after, _, err := state.identity(ctx)
	if err != nil || pairingKey(after.Leaf) != pairingKey(before.Leaf) {
		t.Fatalf("the key after the store choice: %v", err)
	}
	if len(chosen.items) != 1 || len(first.items) != 0 {
		t.Fatalf("the item did not move with the choice: chosen %d, previous %d", len(chosen.items), len(first.items))
	}

	chosen.mu.Lock()
	chosen.locked = true
	chosen.mu.Unlock()
	state, err = loadRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatalf("a locked store stopped the start: %v", err)
	}
	if _, _, err := state.identity(ctx); err == nil {
		t.Fatal("pairing signed without the key")
	}
	chosen.mu.Lock()
	chosen.locked = false
	chosen.mu.Unlock()
	if _, _, err := state.identity(ctx); err == nil {
		t.Fatal("a pairing read asked the store again before the retry time")
	}
	state.keyRetryAt = state.keyRetryAt.Add(-storedKeyRetry)
	opened, _, err := state.identity(ctx)
	if err != nil || pairingKey(opened.Leaf) != pairingKey(before.Leaf) {
		t.Fatalf("the key once the store opened: %v", err)
	}
}

// Unpairing the last computer removes the stored key; the state takes a new
// key of its own, which then moves into the store.
func TestUnpairingTheLastComputerRemovesTheStoredKey(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := createRuntimePairingState(ctx, root); err != nil {
		t.Fatal(err)
	}
	store := &memoryPairingKeys{items: map[string][]byte{}}
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: store})
	s, err := loadRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	before, _, err := s.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var old string
	for revision := range store.items {
		old = revision
	}
	cert, transcript := pairingStatePeer(t)
	key := pairingKey(cert)
	rev, _ := pairingStateRead(t, s)
	if rev, err = s.stage(ctx, rev, cert, transcript, "other computer", ""); err != nil {
		t.Fatal(err)
	}
	if rev, err = s.remove(ctx, rev, key, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = s.finishRemoval(ctx, rev, key, func(context.Context, pairingPeerRecord) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, kept := store.items[old]; kept || len(store.items) != 1 {
		t.Fatalf("the stored key outlived the last pairing: %d items", len(store.items))
	}
	after, _, err := s.identity(ctx)
	if err != nil || pairingKey(after.Leaf) == pairingKey(before.Leaf) {
		t.Fatalf("the state kept the removed key: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, pairingStateFile)); bytes.Contains(data, []byte(`"private_key"`)) {
		t.Fatal("the new key stayed in the pairing state")
	}
}

// Unpairing the last computer while the store is locked keeps the old item's
// name in the state; the next start that finds the store open deletes it.
func TestUnpairingWhileTheStoreIsLockedDeletesTheItemLater(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := createRuntimePairingState(ctx, root); err != nil {
		t.Fatal(err)
	}
	store := &memoryPairingKeys{items: map[string][]byte{}}
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: store})
	s, err := loadRuntimePairingState(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	var old string
	for revision := range store.items {
		old = revision
	}
	cert, transcript := pairingStatePeer(t)
	key := pairingKey(cert)
	rev, _ := pairingStateRead(t, s)
	if rev, err = s.stage(ctx, rev, cert, transcript, "other computer", ""); err != nil {
		t.Fatal(err)
	}
	if rev, err = s.remove(ctx, rev, key, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.locked = true
	store.mu.Unlock()
	if _, err = s.finishRemoval(ctx, rev, key, func(context.Context, pairingPeerRecord) error { return nil }); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(root, pairingStateFile))
	if _, kept := store.items[old]; !kept || !bytes.Contains(data, []byte(old)) {
		t.Fatal("the locked store's item was not kept for a later delete")
	}
	store.mu.Lock()
	store.locked = false
	store.mu.Unlock()
	if _, err = loadRuntimePairingState(ctx, root); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(root, pairingStateFile))
	if _, kept := store.items[old]; kept || bytes.Contains(data, []byte(old)) {
		t.Fatal("the start with an open store did not delete the forgotten item")
	}
}

// The pairing key items lie inside the account's namespace, where a factory
// reset enumerates and deletes the account's secure store items.
func TestFactoryResetEnumeratesThePairingKey(t *testing.T) {
	account := "S-1-5-21-1-2-3-1001"
	prefix := pairingKeyPrefix(credentials.DefaultNamespace, account)
	if !strings.HasPrefix(prefix, credentials.DefaultNamespace+"/"+account+"/") {
		t.Fatalf("the pairing key prefix %q is outside the account's reset targets", prefix)
	}
}

// usePairingKeyStore names ref as the secure store of the runtime state
// folder root until the test ends.
func usePairingKeyStore(t *testing.T, root string, ref *pairingKeyStoreRef) {
	t.Helper()
	setPairingKeyStore(root, ref)
	t.Cleanup(func() { dropPairingKeyStore(root, ref) })
}
