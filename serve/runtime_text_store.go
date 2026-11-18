package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	remoteid "github.com/openabstractions/abstraction-identity/remote"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	credwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-credentials/go/sealed"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	digestfmt "github.com/openabstractions/abstraction-storage/go/digest"
	"github.com/openabstractions/abstraction-storage/go/layout"
	service "github.com/openabstractions/abstraction-storage/go/service"
)

// Stored chat text. A chat request too
// large for one frame names its earlier message lists by digest, and the
// program stores each list here first. Each object is sealed as it arrives:
// AES-256-GCM in 64 KiB frames under a fresh data key, which wrap@1 wraps
// for the writer's account and program with the digest and profile bound.
// No plaintext reaches the disk. An object belongs to its writer: the same
// bytes from another program are that program's own object, and a read by
// any other subject finds nothing.
//
// The records live in memory, apart from the writer records that are
// bounded for every app. A restart ends every writer's identity retention,
// and opening the store removes what an earlier run left. An object goes
// ten minutes after its last write or read, once no request holds it.

// textProfile is the request input profile of stored chat text.
const textProfile = "text"

// textWrapScope is the wrap@1 scope stored chat text keys are wrapped under.
const textWrapScope = "abstraction.storage/input:text"

var (
	errTextRefused  = errors.New("stored text: the writer may not store chat text")
	errTextMismatch = errors.New("stored text: the bytes do not match their digest")
	errTextNotText  = errors.New("stored text: the bytes are not chat text")
)

// textKeys wraps and unwraps data keys for one subject.
type textKeys interface {
	wrap(subject inference.Subject, key, aad []byte) ([]byte, error)
	unwrap(subject inference.Subject, wrapped, aad []byte) ([]byte, error)
}

// holderTextKeys is textKeys over the runtime's credentials holder. self is
// the runtime's own program.
type holderTextKeys struct {
	holder *credentials.Holder
	self   string
}

// wrapSubject is the subject a key is wrapped for and the associated data
// it is bound to. A paired key's program names no file: its
// keys are wrapped for the runtime's own program, with that program name
// bound into the associated data, so only the same paired key opens them.
func (k holderTextKeys) wrapSubject(subject inference.Subject, aad []byte) (credwire.Subject, []byte) {
	if remoteid.ValidSubjectProgram(subject.Program) && k.self != "" {
		bound := make([]byte, 0, len(aad)+len(subject.Program)+1)
		bound = append(append(append(bound, aad...), 0), subject.Program...)
		return credwire.Subject{Account: subject.Account, Program: k.self}, bound
	}
	return credwire.Subject{Account: subject.Account, Program: subject.Program}, aad
}

func (k holderTextKeys) wrap(subject inference.Subject, key, aad []byte) ([]byte, error) {
	caller, bound := k.wrapSubject(subject, aad)
	r := k.holder.WrapKey(caller, textWrapScope, key, bound)
	if r.Outcome != credwire.WrapKeyOutcomeWrapped {
		return nil, fmt.Errorf("stored text: wrap@1 %s", r.Outcome)
	}
	return r.Wrapped, nil
}

func (k holderTextKeys) unwrap(subject inference.Subject, wrapped, aad []byte) ([]byte, error) {
	caller, bound := k.wrapSubject(subject, aad)
	r := k.holder.UnwrapKey(caller, textWrapScope, wrapped, bound)
	if r.Outcome == credwire.UnwrapKeyOutcomeMismatch {
		return nil, errTextKeyGone
	}
	if r.Outcome != credwire.UnwrapKeyOutcomeUnwrapped {
		return nil, fmt.Errorf("stored text: wrap@1 %s", r.Outcome)
	}
	return r.Key, nil
}

// errTextKeyGone is an object's key that the program's key no longer opens:
// the object can never be read again.
var errTextKeyGone = errors.New("stored text: key no longer opens")

type textKey struct{ account, program, digest string }

type textObject struct {
	path    string
	size    int64
	salt    [sealed.SaltBytes]byte
	wrapped []byte
	touched time.Time
	holds   int
	// waiting is set from Commit until a request holds the object: making
	// room leaves it for the request it was uploaded for.
	waiting bool
	// staging is the staging id of an object staged before its digest was
	// known; its key and frames are bound to it.
	staging string
}

// bounds are the associated data obj's key is wrapped with and its frames
// are sealed with.
func (o *textObject) bounds(digest string) (wrap, frames []byte) {
	if o.staging == "" {
		return boundOf(digest), boundOf(digest)
	}
	return unnamedWrapBound(digest, o.staging), unnamedFrameBound(o.staging)
}

type textStore struct {
	dir   string
	owner string
	keys  textKeys
	now   func() time.Time
	// blocked reports a live Block naming the program; nil names none.
	blocked func(ctx context.Context, subject inference.Subject) bool

	// named reads the digests running requests name; ok false keeps all.
	named func() (map[string]bool, bool)
	wake  chan struct{}

	mu      sync.Mutex
	objects map[textKey]*textObject
	// pending counts the uploads staging each object now.
	pending map[textKey]int
	// memory is the bytes each program's objects take in this table, held
	// to perProgram like the program's large requests.
	memory     map[textProgram]int64
	perProgram int64
}

// openTextStore opens the private request-text folder, removing whatever an
// earlier run left there.
func openTextStore(dir, owner string, keys textKeys) (*textStore, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// CACHEDIR.TAG on every system and the Time Machine exclusion on macOS.
	// On Windows the folder lies under the local, unroamed application data.
	if err := layout.MarkNoBackup(dir); err != nil {
		return nil, err
	}
	return &textStore{dir: dir, owner: owner, keys: keys, objects: map[textKey]*textObject{}, pending: map[textKey]int{}, memory: map[textProgram]int64{},
		perProgram: listen.NewRequestTable().CallerShareBytes(), wake: make(chan struct{}, 1)}, nil
}

func (s *textStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func keyOf(subject inference.Subject, digest string) textKey {
	return textKey{subject.Account, ownedProgram(subject.Program), digest}
}

// boundOf is the associated data a stored object is sealed and wrapped with.
func boundOf(digest string) []byte { return []byte("input:" + textProfile + "\x00" + digest) }

// admits reports whether subject may store chat text: a proven program of
// the runtime's own account that no live Block names.
func (s *textStore) admits(ctx context.Context, subject inference.Subject) bool {
	return s.refusal(ctx, subject) == ""
}

// refusal names why subject may not store chat text; "" admits it.
func (s *textStore) refusal(ctx context.Context, subject inference.Subject) string {
	switch {
	case s == nil:
		return "the runtime keeps no chat text"
	case subject.Account != s.owner:
		return "another account"
	case !textSubjectProgram(subject.Program):
		return "no proven program"
	// A script host is one subject for every script it runs; their texts
	// would be one store. Its chats stay inline.
	case identity.ScriptHostProgram(subject.Program, identity.Code{}):
		return "a script host, whose chats stay inline"
	case s.blocked != nil && s.blocked(ctx, subject):
		return "a live block names the program"
	}
	return ""
}

// missing reports which digests subject has not stored. Another subject's
// objects read as missing.
func (s *textStore) missing(subject inference.Subject, digests []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, digest := range digests {
		if s.objects[keyOf(subject, digest)] == nil {
			out = append(out, digest)
		}
	}
	return out
}

// utf8Check checks a stream for valid UTF-8 across write boundaries.
type utf8Check struct {
	carry []byte
	bad   bool
	head  []byte
}

func (c *utf8Check) Write(p []byte) (int, error) {
	if missing := service.HeadBytes - len(c.head); missing > 0 {
		c.head = append(c.head, p[:min(missing, len(p))]...)
	}
	data := append(c.carry, p...)
	cut := len(data)
	// Keep an unfinished rune for the next write.
	for i := len(data) - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				cut = i
			}
			break
		}
	}
	if !utf8.Valid(data[:cut]) {
		c.bad = true
	}
	c.carry = append(c.carry[:0:0], data[cut:]...)
	return len(p), nil
}

func (c *utf8Check) valid() bool {
	return !c.bad && len(c.carry) == 0
}

// textStaging seals one upload as it arrives into the private folder. It is
// the storage writer's staging for uploads admitted on proof of their bytes
// (service.Staging): every such upload is sealed, and Publish decides where
// the verified bytes go by what they are.
type textStaging struct {
	s       *textStore
	subject inference.Subject
	digest  string
	file    *os.File
	w       *sealed.Writer
	check   utf8Check
	salt    [sealed.SaltBytes]byte
	wrapped []byte
	dataKey []byte
	size    int64
	// toStore publishes bytes of another input profile into the content
	// store, once storeAllowed has decided and recorded the publication;
	// nil refuses them.
	toStore      func(ctx context.Context, digest string, size int64, src io.Reader) (bool, error)
	storeAllowed func(ctx context.Context, head []byte) error
	unpended     bool
}

func (s *textStore) stage(ctx context.Context, subject inference.Subject, digest string) (*textStaging, error) {
	if !validGeneratedDigest(digest) {
		return nil, errTextMismatch
	}
	if !s.roomInTable(subject) {
		return nil, errTextTableFull
	}
	dataKey, salt, err := sealed.NewKey()
	if err != nil {
		return nil, err
	}
	wrapped, err := s.keys.wrap(subject, dataKey, boundOf(digest))
	if err != nil {
		clear(dataKey)
		return nil, err
	}
	stream, err := sealed.New(dataKey, salt, boundOf(digest), sealed.Chunk)
	if err != nil {
		clear(dataKey)
		return nil, err
	}
	f, err := os.CreateTemp(s.dir, "text-*")
	if err != nil {
		clear(dataKey)
		return nil, err
	}
	s.mu.Lock()
	s.pending[keyOf(subject, digest)]++
	s.mu.Unlock()
	return &textStaging{s: s, subject: subject, digest: digest, file: f, w: stream.Writer(ctx, f), salt: salt, wrapped: wrapped, dataKey: dataKey}, nil
}

func (t *textStaging) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	//unchecked: utf8Check.Write does not fail
	t.check.Write(p[:n])
	t.size += int64(n)
	return n, err
}

// Discard removes the staged object.
func (t *textStaging) Discard() error {
	t.unpend()
	//unchecked: a discarded stream's sealing error is not needed
	t.w.Close()
	clear(t.dataKey)
	if t.file == nil {
		return nil
	}
	closeErr := t.file.Close()
	err := os.Remove(t.file.Name())
	t.file = nil
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	return errors.Join(closeErr, err)
}

// finish seals the last frame and closes the staged file.
func (t *textStaging) finish() error {
	if err := t.w.Close(); err != nil {
		return err
	}
	return t.file.Close()
}

// Publish keeps verified chat text as the writer's object. Bytes of another
// input profile are opened once more and published plain into the content
// store, as they were before.
func (t *textStaging) Publish(ctx context.Context, head []byte) (bool, error) {
	if err := t.finish(); err != nil {
		return false, err
	}
	// Valid UTF-8 is chat text whatever its first bytes look like; only
	// other bytes may be a picture or audio.
	if !t.check.valid() {
		if inference.InputProfileOf(head) == "" || t.toStore == nil || t.storeAllowed == nil {
			return false, errors.Join(errTextNotText, t.Discard())
		}
		if err := t.storeAllowed(ctx, head); err != nil {
			return false, errors.Join(err, t.Discard())
		}
		stream, err := sealed.New(t.dataKey, t.salt, boundOf(t.digest), sealed.Chunk)
		if err != nil {
			return false, err
		}
		f, err := os.Open(t.file.Name())
		if err != nil {
			return false, err
		}
		opened := stream.Reader(f)
		inStore, err := t.toStore(ctx, t.digest, t.size, opened)
		//unchecked: Reader.Close does not fail
		opened.Close()
		//unchecked: a read-only file, closed before the staged object is removed
		f.Close()
		if err != nil {
			return false, err
		}
		return inStore, t.Discard()
	}
	if !t.s.admits(ctx, t.subject) {
		return false, errTextRefused
	}
	clear(t.dataKey)
	t.unpend()
	key := keyOf(t.subject, t.digest)
	t.s.mu.Lock()
	if old := t.s.objects[key]; old != nil {
		old.touched = t.s.clock()
		t.s.mu.Unlock()
		return false, t.Discard()
	}
	obj := &textObject{path: t.file.Name(), size: t.size, salt: t.salt, wrapped: t.wrapped, touched: t.s.clock(), waiting: true}
	t.s.objects[key] = obj
	t.s.memory[programOf(key)] += obj.weight(key)
	t.s.mu.Unlock()
	t.file = nil
	t.s.changed()
	return false, nil
}

// put stores src as subject's object of digest. The bytes are sealed as they
// are read and checked against digest at the end; a mismatch, bytes that are
// not text, a full disk or a cancelled ctx leave nothing behind.
func (s *textStore) put(ctx context.Context, subject inference.Subject, digest string, src io.Reader) error {
	if !s.admits(ctx, subject) {
		return errTextRefused
	}
	t, err := s.stage(ctx, subject, digest)
	if err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(t, sum), ctxReader{ctx, src}); err != nil {
		return errors.Join(err, t.Discard())
	}
	if digestfmt.Hex(sum.Sum(nil)) != digest {
		return errors.Join(errTextMismatch, t.Discard())
	}
	if _, err := t.Publish(ctx, t.check.head); err != nil {
		return errors.Join(err, t.Discard())
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// open reads subject's object of digest for a chat request of that subject
// (inference.StoredTextReader). The object is held until the reader closes.
// Text another subject stored, and text whose key no longer unwraps, reads
// ContentUnknown.
func (s *textStore) open(ctx context.Context, subject inference.Subject, digest string) (io.ReadCloser, inference.ContentOutcome) {
	if s == nil || subject.Account != s.owner || !textSubjectProgram(subject.Program) {
		return nil, inference.ContentUnknown
	}
	key := keyOf(subject, digest)
	s.mu.Lock()
	obj := s.objects[key]
	if obj == nil {
		s.mu.Unlock()
		return nil, inference.ContentUnknown
	}
	obj.holds++
	obj.waiting = false
	obj.touched = s.clock()
	path, salt, wrapped, size := obj.path, obj.salt, obj.wrapped, obj.size
	wrapBound, frameBound := obj.bounds(digest)
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		obj.holds--
		obj.touched = s.clock()
		s.mu.Unlock()
	}
	dataKey, err := s.keys.unwrap(subject, wrapped, wrapBound)
	if err != nil {
		release()
		if errors.Is(err, errTextKeyGone) {
			s.dropUnreadable(key, obj)
		}
		return nil, inference.ContentUnknown
	}
	stream, err := sealed.New(dataKey, salt, frameBound, sealed.Chunk)
	clear(dataKey)
	if err != nil {
		release()
		return nil, inference.ContentUnavailable
	}
	f, err := os.Open(path)
	if err != nil {
		release()
		return nil, inference.ContentUnavailable
	}
	return &textReader{Reader: stream.Reader(f), file: f, release: release, size: size}, inference.ContentResolved
}

// dropUnreadable forgets obj and removes its file once nothing holds it, so
// the program's next upload of the same text stores it again.
func (s *textStore) dropUnreadable(key textKey, obj *textObject) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects[key] != obj || obj.holds > 0 {
		return
	}
	if err := os.Remove(obj.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	s.forgetLocked(key)
}

type textReader struct {
	*sealed.Reader
	// size is the object's plaintext length.
	size    int64
	file    *os.File
	once    sync.Once
	release func()
}

// Size is the object's plaintext length, known without reading it.
func (r *textReader) Size() int64 { return r.size }

func (r *textReader) Close() error {
	var err error
	r.once.Do(func() {
		//unchecked: Reader.Close does not fail
		r.Reader.Close()
		err = r.file.Close()
		r.release()
	})
	return err
}

// hold keeps subject's objects of digests while a request that names them
// runs. The returned function ends the hold.
func (s *textStore) hold(subject inference.Subject, digests []string) func() {
	_, release := s.holdSized(subject, digests)
	return release
}

// holdSized holds subject's objects of digests in one locked step and
// answers each one's size, or -1 for an object subject has not stored. The
// sweep and making room keep a held object until release runs.
func (s *textStore) holdSized(subject inference.Subject, digests []string) ([]int64, func()) {
	sizes := make([]int64, len(digests))
	// The subjects open reads as unknown hold nothing.
	known := s != nil && subject.Account == s.owner && textSubjectProgram(subject.Program)
	if !known {
		for i := range sizes {
			sizes[i] = -1
		}
		return sizes, func() {}
	}
	s.mu.Lock()
	var held []*textObject
	for i, digest := range digests {
		sizes[i] = -1
		if obj := s.objects[keyOf(subject, digest)]; obj != nil {
			obj.holds++
			obj.waiting = false
			held = append(held, obj)
			sizes[i] = obj.size
		}
	}
	s.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			for _, obj := range held {
				obj.holds--
				obj.touched = s.clock()
			}
		})
	}
	return sizes, release
}

// sweep removes every object that no reader holds, no running request names
// (named, the runtime's request input holders) and whose identity retention
// has passed. It returns how many it removed and when the next object is due,
// zero when none is left.
func (s *textStore) sweep() (int, time.Time) {
	removed, _, next := s.sweepFreed()
	return removed, next
}

// sweepFreed is sweep that also reports the plaintext bytes it freed.
func (s *textStore) sweepFreed() (int, int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	var freed int64
	now := s.clock()
	var next time.Time
	due := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	var named map[string]bool
	asked, known := false, true
	for key, obj := range s.objects {
		if at := obj.touched.Add(service.RequestRetention); obj.holds > 0 || now.Before(at) {
			if floor := now.Add(time.Minute); at.Before(floor) {
				at = floor
			}
			due(at)
			continue
		}
		if !asked && s.named != nil {
			// The holders read the runtime's operations; the store lock only
			// guards this map.
			named, known = s.named()
			asked = true
		}
		if !known || named[key.digest] {
			due(now.Add(time.Minute))
			continue
		}
		if err := os.Remove(obj.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			due(now.Add(time.Minute))
			continue
		}
		s.forgetLocked(key)
		removed++
		freed += obj.size
	}
	return removed, freed, next
}

// changed wakes the sweep after an object was added.
func (s *textStore) changed() {
	if s.wake == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// serveSweep sweeps at each stored object's expiry until ctx ends. With no object stored it waits on the next upload and costs nothing.
func (s *textStore) serveSweep(ctx context.Context) {
	var timer *time.Timer
	for {
		_, next := s.sweep()
		var alarm <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(max(0, next.Sub(s.clock())))
			alarm = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-alarm:
		case <-s.wake:
		}
		if timer != nil {
			timer.Stop()
			timer = nil
		}
	}
}

// textStoreDir is the account's private request-text folder, beside the
// content store and outside every keep location and archive.
func textStoreDir(state string) string { return filepath.Join(state, "request-text") }

// staged reports whether an upload is staging key's object now.
func (s *textStore) staged(key textKey) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending[key] > 0
}

// unpend ends this upload's count in pending; the caller may hold no lock.
func (t *textStaging) unpend() {
	if t.unpended {
		return
	}
	t.unpended = true
	key := keyOf(t.subject, t.digest)
	t.s.mu.Lock()
	if t.s.pending[key]--; t.s.pending[key] <= 0 {
		delete(t.s.pending, key)
	}
	t.s.mu.Unlock()
}

// KeepsIdentity reports that chat text keeps its committed result with the
// object: the writer's shared request records hold none.
func (t *textStaging) KeepsIdentity([]byte) bool { return t.check.valid() }

// makeRoom frees about need bytes before an upload is refused for want of
// disk space: first every expired object, then idle
// objects of any program, oldest first. Idle text is a copy its writer
// sends again after content:unknown. It never removes an object a reader
// holds or a running request names. It returns the plaintext bytes freed.
// makeRoom frees idle text for an upload of asker. Text waiting for its
// request is kept only for its own program: another program's waiting text
// yields like idle text.
func (s *textStore) makeRoom(asker textProgram, need int64) int64 {
	_, freed, _ := s.sweepFreed()
	if freed >= need {
		return freed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var idle []textKey
	for key, obj := range s.objects {
		if obj.holds == 0 && !(obj.waiting && programOf(key) == asker) {
			idle = append(idle, key)
		}
	}
	if len(idle) == 0 {
		return freed
	}
	named, known := map[string]bool{}, true
	if s.named != nil {
		named, known = s.named()
	}
	if !known {
		return freed
	}
	sort.Slice(idle, func(i, j int) bool { return s.objects[idle[i]].touched.Before(s.objects[idle[j]].touched) })
	for _, key := range idle {
		if freed >= need {
			break
		}
		obj := s.objects[key]
		if named[key.digest] {
			continue
		}
		if err := os.Remove(obj.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		s.forgetLocked(key)
		freed += obj.size
	}
	return freed
}

// textSource reads one object at any offset for content-reader@1, opening
// the frame that holds it. The object is held until Close.
type textSource struct {
	file    *os.File
	stream  *sealed.Stream
	size    int64
	frame   int64
	buf     []byte
	plain   []byte
	once    sync.Once
	release func()
}

func (t *textSource) Size() int64 { return t.size }

func (t *textSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= t.size {
		return 0, io.EOF
	}
	step := int64(t.stream.FramePlain())
	n := 0
	for n < len(p) && off < t.size {
		k := off / step
		if t.plain == nil || t.frame != k {
			plain, err := t.stream.FrameAt(t.file, k, t.buf)
			if err != nil {
				t.plain = nil
				return n, err
			}
			t.buf, t.plain, t.frame = plain[:cap(plain)], plain, k
		}
		c := copy(p[n:], t.plain[off-k*step:])
		if c == 0 {
			return n, sealed.ErrDamaged
		}
		n += c
		off += int64(c)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (t *textSource) Close() error {
	var err error
	t.once.Do(func() {
		err = t.file.Close()
		t.release()
	})
	return err
}

// openAt opens subject's object of digest for reading at any offset, held
// until the source closes; nil when there is none.
func (s *textStore) openAt(subject inference.Subject, digest string) *textSource {
	key := keyOf(subject, digest)
	s.mu.Lock()
	obj := s.objects[key]
	if obj == nil {
		s.mu.Unlock()
		return nil
	}
	obj.holds++
	obj.waiting = false
	obj.touched = s.clock()
	path, salt, wrapped, size := obj.path, obj.salt, obj.wrapped, obj.size
	wrapBound, frameBound := obj.bounds(digest)
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		obj.holds--
		obj.touched = s.clock()
		s.mu.Unlock()
	}
	dataKey, err := s.keys.unwrap(subject, wrapped, wrapBound)
	if err != nil {
		release()
		return nil
	}
	stream, err := sealed.New(dataKey, salt, frameBound, sealed.Chunk)
	clear(dataKey)
	if err != nil {
		release()
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		release()
		return nil
	}
	return &textSource{file: f, stream: stream, size: size, frame: -1, release: release}
}

// textProgram names one program of one account.
type textProgram struct{ account, program string }

func programOf(key textKey) textProgram { return textProgram{key.account, key.program} }

// textObjectOverhead is the table's own memory for one object, above the
// strings it keeps.
const textObjectOverhead = 256

func (o *textObject) weight(key textKey) int64 {
	return int64(textObjectOverhead + len(o.path) + len(o.wrapped) + len(key.account) + len(key.program) + len(key.digest))
}

// errTextTableFull refuses an object of a program whose objects fill its
// share of the table and none of which is idle.
var errTextTableFull = errors.New("stored text: the program's stored texts are at their limit")

// forgetLocked removes key's object from the table. The caller holds s.mu.
func (s *textStore) forgetLocked(key textKey) {
	if obj := s.objects[key]; obj != nil {
		p := programOf(key)
		if s.memory[p] -= obj.weight(key); s.memory[p] <= 0 {
			delete(s.memory, p)
		}
		delete(s.objects, key)
	}
}

// roomInTable reports whether subject may add an object, first removing
// its own oldest idle objects while its share is full.
func (s *textStore) roomInTable(subject inference.Subject) bool {
	p := programOf(keyOf(subject, ""))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory[p] < s.perProgram {
		return true
	}
	var idle []textKey
	for key, obj := range s.objects {
		if programOf(key) == p && obj.holds == 0 && !obj.waiting {
			idle = append(idle, key)
		}
	}
	// A running operation's named texts stay: its body is still to be
	// written from them.
	named, known := map[string]bool{}, true
	if s.named != nil {
		named, known = s.named()
	}
	if !known {
		return false
	}
	sort.Slice(idle, func(i, j int) bool { return s.objects[idle[i]].touched.Before(s.objects[idle[j]].touched) })
	for _, key := range idle {
		if s.memory[p] < s.perProgram {
			break
		}
		if named[key.digest] {
			continue
		}
		if err := os.Remove(s.objects[key].path); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		s.forgetLocked(key)
	}
	return s.memory[p] < s.perProgram
}

// present reports whether subject stored digest. An object found is held
// for the request it is about to be named in, as a fresh upload is, until a
// request reads it or it expires.
func (s *textStore) present(subject inference.Subject, digest string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj := s.objects[keyOf(subject, digest)]
	if obj == nil {
		return false
	}
	obj.waiting = true
	return true
}

// textSubjectProgram reports a program that may own stored chat text: a
// proven local program, or a paired key writing its own records.
func textSubjectProgram(program string) bool {
	return identity.ValidSubjectProgram(program) || remoteid.ValidSubjectProgram(program)
}

// ownedProgram is the spelling a subject's records keep: a paired key as it
// is, a local program normalized.
func ownedProgram(program string) string {
	if remoteid.ValidSubjectProgram(program) {
		return program
	}
	return identity.NormalizeSubjectProgram(program)
}

// sameOwnedProgram compares two record owners: a paired key only to itself,
// local programs by identity.
func sameOwnedProgram(a, b string) bool {
	if remoteid.ValidSubjectProgram(a) || remoteid.ValidSubjectProgram(b) {
		return a == b
	}
	return identity.SameSubjectProgram(a, b)
}
