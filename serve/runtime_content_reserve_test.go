package main

import (
	"bytes"
	"os"
	"sync"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
)

// STO-W17 through the runtime's content store: two concurrent commitBytes
// callers of one digest both resolve while a storage writer is midway through
// its own reservation and a Place writer holds the shared one. Neither
// writer's bytes are touched.
func TestRuntimeContentConcurrentCommitsBothResolve(t *testing.T) {
	state := t.TempDir()
	runtimeOptions, _ := isolatedRuntime(t)
	content, err := composeContent(runtimeOptions, state, testRights(t, state))
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("runtime content delivered twice. "), 64)
	digest := digestOf(body)

	midway, err := content.store.Reserve(digest, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(content.store.Path(midway), body[:10], 0o600); err != nil {
		t.Fatal(err)
	}
	shared, err := content.store.Place(digest, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(content.store.Path(shared), body[:20], 0o600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	outcomes := make([]inference.ContentOutcome, 2)
	for i := range outcomes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcomes[i] = content.commitBytes(digest, body)
		}()
	}
	wg.Wait()
	for i, outcome := range outcomes {
		if outcome != inference.ContentResolved {
			t.Fatalf("caller %d: %v", i, outcome)
		}
	}
	found, ok := content.store.Find(digest)
	if !ok {
		t.Fatal("digest not committed")
	}
	if got, err := os.ReadFile(content.store.Path(found)); err != nil || !bytes.Equal(got, body) {
		t.Fatal("committed bytes differ", err)
	}
	if got, err := os.ReadFile(content.store.Path(midway)); err != nil || !bytes.Equal(got, body[:10]) {
		t.Fatal("the storage writer's reservation was touched", err)
	}
	if got, err := os.ReadFile(content.store.Path(shared)); err != nil || !bytes.Equal(got, body[:20]) {
		t.Fatal("the shared reservation was touched", err)
	}
	if err := content.store.Commit(midway); err != nil {
		t.Fatal("the storage writer's later commit", err)
	}
	if _, err := os.Stat(content.store.Path(midway)); !os.IsNotExist(err) {
		t.Fatal("the storage writer's reservation stays after its commit", err)
	}
}
