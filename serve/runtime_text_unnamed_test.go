package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-credentials/go/sealed"

	inference "github.com/openabstractions/abstraction-inference/go"
)

// stageText stages text unnamed for textApp and commits it.
func stageText(t *testing.T, s *textStore, text []byte) (string, func()) {
	t.Helper()
	st, err := s.stageUnnamed(context.Background(), textApp)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range slices.Chunk(text, 100<<10) {
		if _, err := st.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	digest, release, err := st.Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return digest, release
}

// openedText reads textApp's object of digest, reporting whether it opened
// and read to its end.
func openedText(s *textStore, digest string) ([]byte, bool) {
	r, outcome := s.open(context.Background(), textApp, digest)
	if outcome != inference.ContentResolved {
		return nil, false
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	return b, err == nil
}

// Text staged before its digest is known is committed under the digest of
// its bytes, reads back whole for its writer and nobody else, and is held
// until its request lets it go.
func TestUnnamedStageCommitsUnderItsDigest(t *testing.T) {
	s, _, _ := newTextStore(t)
	text, want := chatText(300 << 10)
	digest, release := stageText(t, s, text)
	if digest != want {
		t.Fatalf("committed as %s, want %s", digest, want)
	}
	if got, outcome := readText(t, s, textApp, digest); outcome != inference.ContentResolved || !bytes.Equal(got, text) {
		t.Fatalf("read back %d bytes, %v", len(got), outcome)
	}
	other := inference.Subject{Account: textApp.Account, Program: textApp.Program + "-other"}
	if _, outcome := readText(t, s, other, digest); outcome != inference.ContentUnknown {
		t.Fatalf("another program read %v", outcome)
	}
	if sizes, held := s.holdSized(textApp, []string{digest}); sizes[0] != int64(len(text)) {
		t.Fatalf("size %d", sizes[0])
	} else {
		held()
	}
	s.mu.Lock()
	holds := s.objects[keyOf(textApp, digest)].holds
	s.mu.Unlock()
	release()
	release()
	s.mu.Lock()
	after := s.objects[keyOf(textApp, digest)].holds
	s.mu.Unlock()
	if holds != 1 || after != 0 {
		t.Fatalf("holds %d while the request runs, %d after", holds, after)
	}
}

// A staged object opens only under its own digest and staging id, and each
// frame only in its place.
func TestStagedFileCannotOpenAsAnother(t *testing.T) {
	s, _, _ := newTextStore(t)
	first, _ := chatText(200 << 10)
	second := bytes.Repeat([]byte("b"), 200<<10)
	a, _ := stageText(t, s, first)
	b, _ := stageText(t, s, second)
	key := func(d string) textKey { return keyOf(textApp, d) }
	s.mu.Lock()
	objA, objB := s.objects[key(a)], s.objects[key(b)]
	saved := *objA
	s.mu.Unlock()
	opens := func(name string) {
		t.Helper()
		if got, ok := openedText(s, a); ok && bytes.Equal(got, first) {
			t.Fatalf("%s: the object still opened", name)
		}
		s.mu.Lock()
		*objA = saved
		s.mu.Unlock()
	}
	// Another object's digest: the record names b's digest under a's key.
	s.mu.Lock()
	s.objects[key(b)], s.objects[key(a)] = objA, objB
	s.mu.Unlock()
	if _, ok := openedText(s, b); ok {
		t.Fatal("a staged object opened under another digest")
	}
	s.mu.Lock()
	s.objects[key(a)], s.objects[key(b)] = objA, objB
	s.mu.Unlock()
	// Another staging id.
	s.mu.Lock()
	objA.staging = objB.staging
	s.mu.Unlock()
	opens("another staging id")
	// Another staging file under a's key and id.
	s.mu.Lock()
	objA.path = objB.path
	s.mu.Unlock()
	opens("another staging file")
	// Two frames swapped in place.
	sealedBytes, err := os.ReadFile(objA.path)
	if err != nil {
		t.Fatal(err)
	}
	// Each full frame is its 4-byte length, a chunk and the GCM tag.
	frame := 4 + sealed.Chunk + 16
	swapped := append(append(append([]byte(nil), sealedBytes[frame:2*frame]...), sealedBytes[:frame]...), sealedBytes[2*frame:]...)
	if err := os.WriteFile(objA.path, swapped, 0o600); err != nil {
		t.Fatal(err)
	}
	opens("frames swapped")
}

// A crash before commit leaves sealed bytes under a key that was never
// wrapped: no plaintext reaches the disk, and the next start removes them.
func TestCrashBeforeCommitLeavesNothingReadable(t *testing.T) {
	s, keys, _ := newTextStore(t)
	text := bytes.Repeat([]byte("a secret line of chat\n"), 20<<10)
	st, err := s.stageUnnamed(context.Background(), textApp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(text); err != nil {
		t.Fatal(err)
	}
	// The process stops here, its frames sealed on disk and its data key
	// never wrapped.
	if err := st.w.Close(); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	records := len(s.objects)
	s.mu.Unlock()
	if records != 0 {
		t.Fatalf("%d records before commit", records)
	}
	files, _ := filepath.Glob(filepath.Join(s.dir, "text-*"))
	if len(files) != 1 {
		t.Fatalf("staging files %v", files)
	}
	onDisk, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(onDisk) == 0 || bytes.Contains(onDisk, []byte("a secret line")) {
		t.Fatalf("the staging file holds %d bytes of plaintext or none", len(onDisk))
	}
	st.file.Close()
	again, err := openTextStore(s.dir, textOwner, keys)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(again.dir, "text-*")); len(left) != 0 {
		t.Fatalf("the start left %v", left)
	}
}

// An object its writer already stored under the same digest wins at commit:
// it is touched and held, and the staging is dropped.
func TestExistingDigestWinsAtCommit(t *testing.T) {
	s, _, now := newTextStore(t)
	text, digest := chatText(150 << 10)
	if err := s.put(context.Background(), textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	existing := s.objects[keyOf(textApp, digest)]
	s.mu.Unlock()
	*now = now.Add(5 * 60e9)
	got, release := stageText(t, s, text)
	defer release()
	s.mu.Lock()
	kept := s.objects[keyOf(textApp, digest)]
	s.mu.Unlock()
	if got != digest || kept != existing || kept.holds != 1 || !kept.touched.Equal(*now) || kept.staging != "" {
		t.Fatalf("commit kept %p (existing %p), holds %d, touched %v", kept, existing, kept.holds, kept.touched)
	}
	if files, _ := filepath.Glob(filepath.Join(s.dir, "text-*")); len(files) != 1 {
		t.Fatalf("files %v, want the existing object's alone", files)
	}
}

// Stagings opened together each find room in the program's share; the one
// whose commit would pass it is refused while the others are held.
func TestUnnamedCommitsAskTheTableAgain(t *testing.T) {
	s, _, _ := newTextStore(t)
	s.perProgram = 1
	base, _ := os.ReadDir(s.dir)
	var stagings []*unnamedStaging
	for i := range 2 {
		st, err := s.stageUnnamed(context.Background(), textApp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write(bytes.Repeat([]byte{'a' + byte(i)}, 1000)); err != nil {
			t.Fatal(err)
		}
		stagings = append(stagings, st)
	}
	_, release, err := stagings[0].Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, _, err := stagings[1].Commit(context.Background()); !errors.Is(err, errTextTableFull) {
		t.Fatalf("a commit past the program's share: %v", err)
	}
	if entries, _ := os.ReadDir(s.dir); len(entries) != 1+len(base) {
		t.Errorf("%d files in the text folder", len(entries))
	}
}

// A staging asks the disk for room a step ahead of what it writes and
// stops at the floor; what it wrote is then discarded.
func TestUnnamedStagingStopsAtTheDiskFloor(t *testing.T) {
	s, _, _ := newTextStore(t)
	base, _ := os.ReadDir(s.dir)
	st, err := s.stageUnnamed(context.Background(), textApp)
	if err != nil {
		t.Fatal(err)
	}
	var asked []int64
	st.room = func(need int64) bool {
		asked = append(asked, need)
		return len(asked) < 3
	}
	chunk := bytes.Repeat([]byte{'x'}, 1<<20)
	written := 0
	for ; written < 64; written++ {
		if _, err := st.Write(chunk); err != nil {
			// A refusal for good, naming the disk: room comes back only when
			// someone makes it.
			if !errors.Is(err, errNoDiskRoom) || !errors.Is(err, gateway.ErrStoreRefused) || !strings.Contains(err.Error(), diskOf(s.dir)) {
				t.Fatal(err)
			}
			break
		}
	}
	if written != 16 || len(asked) != 3 || asked[0] != unnamedRoomStep {
		t.Fatalf("wrote %d MiB, asked %v", written, asked)
	}
	st.Discard()
	if entries, _ := os.ReadDir(s.dir); len(entries) != len(base) {
		t.Errorf("the discarded staging left a file: %d entries", len(entries))
	}
}
