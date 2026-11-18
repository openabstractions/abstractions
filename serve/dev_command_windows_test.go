//go:build windows

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// A key made in this account's store is signable; its entry passes the
// elevated write step once, read from a handover file that step deletes,
// lists in --json with its thumbprint, and the remove step and the store
// removal take it away again.
func TestDevTrustKeyRoundTrip(t *testing.T) {
	store := windowsDevStore{}
	publisher := testDevPublisher(t)
	public, _, err := store.create(publisher, "")
	if err != nil {
		t.Skipf("no certificate store here: %v", err)
	}
	t.Cleanup(func() { _ = store.remove(public) })
	thumb, ok := store.signable(public)
	if !ok || len(thumb) != 40 {
		t.Fatalf("signable %q %v", thumb, ok)
	}
	name, raw, err := identity.EncodeDevTrustEntry(identity.DevKey{Platform: "windows", PublicKey: public,
		Publisher: publisher, Created: time.Now().UTC().Truncate(time.Second), CreatedBy: devAccount()})
	if err != nil {
		t.Fatal(err)
	}
	folder := testListFolder(t)
	handover := filepath.Join(t.TempDir(), "entry.json")
	if err := os.WriteFile(handover, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDevTrustEntry(folder, handover, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(handover); !os.IsNotExist(err) {
		t.Fatalf("the handover file stays: %v", err)
	}
	written, err := os.ReadFile(filepath.Join(folder, name))
	if err != nil || !bytes.Equal(written, raw) {
		t.Fatalf("entry %v", err)
	}
	key, err := identity.DecodeDevTrustEntry(name, written, "windows")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printDevKeys(&out, []identity.DevKey{key}, store, true); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Format int            `json:"format"`
		Keys   []devListedKey `json:"keys"`
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil || listed.Format != 1 || len(listed.Keys) != 1 ||
		!listed.Keys[0].Signable || listed.Keys[0].Thumbprint != thumb || listed.Keys[0].KeyID != key.KeyID {
		t.Fatalf("list %s %v", out.String(), err)
	}
	if err := os.WriteFile(handover, []byte(strings.Replace(string(raw), "}", `,"extra":1}`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDevTrustEntry(folder, handover, ""); err == nil {
		t.Fatal("an entry with an unknown field was written")
	}
	if err := removeDevTrustEntry(folder, key.KeyID[:8]); err == nil {
		t.Fatal("remove-entry took a prefix")
	}
	if err := removeDevTrustEntry(folder, key.KeyID); err != nil {
		t.Fatal(err)
	}
	if err := store.remove(public); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.signable(public); ok {
		t.Fatal("the private key stays after removal")
	}
	if code := devCommand([]string{"trust", "--bogus"}, &out, &out); code != devExitUsage {
		t.Fatalf("usage exit %d", code)
	}
}

// trust --entry-file makes the key and its entry file with no elevated step,
// and write-entry accepts that file.
func TestDevTrustEntryFileNeedsNoElevation(t *testing.T) {
	devElevate = func([]string) error { t.Fatal("trust --entry-file elevated"); return nil }
	t.Cleanup(func() { devElevate = elevateSelf })
	entry := filepath.Join(t.TempDir(), "entry.json")
	var out, errs bytes.Buffer
	if code := devCommand([]string{"trust", "--publisher", testDevPublisher(t), "--entry-file", entry}, &out, &errs); code != devExitDone {
		t.Skipf("no certificate store here: %d %s", code, errs.String())
	}
	raw, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		KeyID     string `json:"key_id"`
		PublicKey []byte `json:"public_key"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windowsDevStore{}.remove(probe.PublicKey) })
	if !strings.Contains(out.String(), probe.KeyID) || !strings.Contains(out.String(), "signtool sign") {
		t.Fatalf("output %q", out.String())
	}
	folder := testListFolder(t)
	if _, err := writeDevTrustEntry(folder, entry, ""); err != nil {
		t.Fatal(err)
	}
}

// testDevPublisher is a publisher name no real key uses, so a test
// certificate's subject never matches one the owner made. Tests remove only
// the certificate they made, matched by its exact bytes.
func testDevPublisher(t *testing.T) string {
	t.Helper()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return "oa-test-" + hex.EncodeToString(b[:])
}
