package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"

	"github.com/openabstractions/abstraction-credentials/go/sealed"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	digestfmt "github.com/openabstractions/abstraction-storage/go/digest"
)

// Request inputs staged before their digest is known.
// The gateway reads a chat body as it arrives and stores a list, a long text
// or a picture while its JSON is still being read. Each chunk is sealed
// under a fresh data key with the profile, a random staging id and the
// chunk's index bound, and SHA-256 runs over the plaintext in the same pass.
// Commit takes the digest from that hash and only then wraps the data key,
// bound to the profile, the digest and the staging id. Bytes left by a crash
// before commit are sealed under a key that existed only in memory, and
// opening the store removes them with everything else an earlier run left.

// unnamedFrameBound is the associated data a staged object's frames are
// sealed with.
func unnamedFrameBound(staging string) []byte {
	return []byte("input:" + textProfile + "\x00staging:" + staging)
}

// unnamedWrapBound is the associated data a staged object's data key is
// wrapped with at commit.
func unnamedWrapBound(digest, staging string) []byte {
	return []byte("input:" + textProfile + "\x00" + digest + "\x00staging:" + staging)
}

// unnamedStaging is one request input sealed as it arrives, named at commit.
type unnamedStaging struct {
	s       *textStore
	subject inference.Subject
	id      string
	file    *os.File
	w       *sealed.Writer
	sum     hash.Hash
	check   utf8Check
	salt    [sealed.SaltBytes]byte
	dataKey []byte
	size    int64
	// input is a picture or a recording: it is published into the content
	// store at commit whatever its bytes, though they read as UTF-8, as a
	// silent recording's do.
	input bool
	// toStore and storeAllowed publish a picture into the content store, as
	// textStaging's do.
	toStore      func(ctx context.Context, digest string, size int64, src io.Reader) (bool, error)
	storeAllowed func(ctx context.Context, digest string, head []byte) error
	// room reports whether the disk keeps its floor after need more bytes,
	// as the storage writer's guard decides for an upload; nil does not
	// ask. roomFor is the size up to which it answered yes.
	room    func(need int64) bool
	roomFor int64
	// fresh and key name the object this staging's Commit added to the
	// table, for dropFresh.
	fresh *textObject
	key   textKey
}

// unnamedRoomStep is how far ahead a staging asks for disk room.
const unnamedRoomStep = 8 << 20

// errNoDiskRoom is a staging the disk had no room for above its floor.
var errNoDiskRoom = errors.New("the disk is full: there is not enough space above the free space OpenAbstractions keeps")

// stageUnnamed opens a staging writer for one input of subject whose digest
// is known when it is committed. The caller has admitted subject.
func (s *textStore) stageUnnamed(ctx context.Context, subject inference.Subject) (*unnamedStaging, error) {
	if !s.roomInTable(subject) {
		return nil, errTextTableFull
	}
	var id [16]byte
	//unchecked: crypto/rand.Read never returns an error (Go 1.24+)
	rand.Read(id[:])
	staging := hex.EncodeToString(id[:])
	dataKey, salt, err := sealed.NewKey()
	if err != nil {
		return nil, err
	}
	stream, err := sealed.New(dataKey, salt, unnamedFrameBound(staging), sealed.Chunk)
	if err != nil {
		clear(dataKey)
		return nil, err
	}
	f, err := os.CreateTemp(s.dir, "text-*")
	if err != nil {
		clear(dataKey)
		return nil, err
	}
	return &unnamedStaging{s: s, subject: subject, id: staging, file: f, w: stream.Writer(ctx, f), sum: sha256.New(), salt: salt, dataKey: dataKey}, nil
}

func (t *unnamedStaging) Write(p []byte) (int, error) {
	if t.file == nil {
		return 0, os.ErrClosed
	}
	if t.room != nil && t.size+int64(len(p)) > t.roomFor {
		need := max(int64(unnamedRoomStep), int64(len(p)))
		if !t.room(need) {
			return 0, fmt.Errorf("%w: %w on %s; make room there and send it again", gateway.ErrStoreRefused, errNoDiskRoom, diskOf(t.s.dir))
		}
		t.roomFor = t.size + need
	}
	n, err := t.w.Write(p)
	t.sum.Write(p[:n])
	//unchecked: utf8Check.Write does not fail
	t.check.Write(p[:n])
	t.size += int64(n)
	return n, err
}

// Discard removes the staged bytes and forgets the data key.
func (t *unnamedStaging) Discard() {
	clear(t.dataKey)
	if t.file == nil {
		return
	}
	//unchecked: a discarded stream's sealing error is not needed
	t.w.Close()
	//unchecked: the file is removed next
	t.file.Close()
	//unchecked: a staging file that stays is sealed under a key now gone, and the next start removes it
	os.Remove(t.file.Name())
	t.file = nil
}

// Commit names the staged bytes by their digest. Valid UTF-8 becomes
// subject's stored text, held for the request until release runs; an
// object subject already stored under that digest wins and the staging is
// dropped. Other bytes are a picture, published into the content store.
func (t *unnamedStaging) Commit(ctx context.Context) (digest string, release func(), err error) {
	if t.file == nil {
		return "", nil, os.ErrClosed
	}
	if err := t.w.Close(); err != nil {
		t.Discard()
		return "", nil, err
	}
	if err := t.file.Close(); err != nil {
		t.Discard()
		return "", nil, err
	}
	digest = digestfmt.Hex(t.sum.Sum(nil))
	if t.input || !t.check.valid() {
		return digest, func() {}, t.publishPicture(ctx, digest)
	}
	if !t.s.admits(ctx, t.subject) {
		t.Discard()
		return "", nil, errTextRefused
	}
	wrapped, err := t.s.keys.wrap(t.subject, t.dataKey, unnamedWrapBound(digest, t.id))
	clear(t.dataKey)
	if err != nil {
		t.Discard()
		return "", nil, err
	}
	key := keyOf(t.subject, digest)
	// Stagings opened together each found room; the table is asked again
	// for the one that adds an object.
	t.s.mu.Lock()
	_, existing := t.s.objects[key]
	t.s.mu.Unlock()
	if !existing && !t.s.roomInTable(t.subject) {
		t.Discard()
		return "", nil, errTextTableFull
	}
	t.s.mu.Lock()
	obj := t.s.objects[key]
	if obj != nil {
		obj.touched = t.s.clock()
	} else {
		obj = &textObject{path: t.file.Name(), size: t.size, salt: t.salt, wrapped: wrapped, touched: t.s.clock(), staging: t.id}
		t.s.objects[key] = obj
		t.fresh, t.key = obj, key
		t.s.memory[programOf(key)] += obj.weight(key)
		t.file = nil
	}
	obj.holds++
	t.s.mu.Unlock()
	t.Discard()
	t.s.changed()
	return digest, t.s.releaser(obj), nil
}

// publishPicture opens the staged bytes once and publishes them into the
// content store, when the head names an input profile subject may store.
func (t *unnamedStaging) publishPicture(ctx context.Context, digest string) error {
	defer t.Discard()
	if inference.InputProfileOf(t.check.head) == "" || t.toStore == nil || t.storeAllowed == nil {
		return errTextNotText
	}
	if err := t.storeAllowed(ctx, digest, t.check.head); err != nil {
		return err
	}
	stream, err := sealed.New(t.dataKey, t.salt, unnamedFrameBound(t.id), sealed.Chunk)
	if err != nil {
		return err
	}
	f, err := os.Open(t.file.Name())
	if err != nil {
		return err
	}
	defer f.Close()
	opened := stream.Reader(f)
	defer opened.Close()
	_, err = t.toStore(ctx, digest, t.size, opened)
	return err
}

// dropFresh removes the object this staging's Commit added once the request
// it was written for ended unused: at once, not at the store's cleanup.
// An object that was there before, or that another request holds or a
// running request names, stays.
func (t *unnamedStaging) dropFresh() {
	if t.fresh == nil {
		return
	}
	s, obj, key := t.s, t.fresh, t.key
	t.fresh = nil
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects[key] != obj || obj.holds > 0 || obj.waiting {
		return
	}
	if s.named != nil {
		// The holders read the runtime's operations; the store lock only
		// guards this map.
		if named, known := s.named(); !known || named[key.digest] {
			return
		}
	}
	if err := os.Remove(obj.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	s.forgetLocked(key)
}

// releaser ends one hold on obj, once.
func (s *textStore) releaser(obj *textObject) func() {
	done := false
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !done {
			done = true
			obj.holds--
			obj.touched = s.clock()
		}
	}
}
