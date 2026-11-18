//go:build darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// oaTestKeychain is a new unlocked keychain named oa-test-<random>, off the
// search list, deleted at cleanup.
func oaTestKeychain(t *testing.T) string {
	t.Helper()
	var tag, pass [8]byte
	if _, err := rand.Read(tag[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(pass[:]); err != nil {
		t.Fatal(err)
	}
	kc := filepath.Join(t.TempDir(), "oa-test-"+hex.EncodeToString(tag[:])+".keychain-db")
	pw := hex.EncodeToString(pass[:])
	for _, args := range [][]string{{"create-keychain", "-p", pw, kc}, {"unlock-keychain", "-p", pw, kc}} {
		if out, err := exec.Command("/usr/bin/security", args...).CombinedOutput(); err != nil {
			t.Skipf("no keychain here: %v %s", err, out)
		}
	}
	t.Cleanup(func() { exec.Command("/usr/bin/security", "delete-keychain", kc).Run() })
	return kc
}

// trust --entry-file on macOS makes a non-extractable key in the keychain
// with no elevated step and writes its entry new; the entry parses as a
// darwin entry for the key's certificate, and removal takes the identity
// out of the keychain.
func TestDarwinDevKeyEntryFile(t *testing.T) {
	store := darwinDevStore{keychain: oaTestKeychain(t)}
	devElevate = func([]string) error { t.Fatal("trust --entry-file elevated"); return nil }
	t.Cleanup(func() { devElevate = elevateSelf })
	var tag [6]byte
	rand.Read(tag[:])
	publisher := "oa-test-" + hex.EncodeToString(tag[:])
	entry := filepath.Join(t.TempDir(), "entry.json")
	var out bytes.Buffer
	if err := exportDevKey(&out, store, publisher, "", entry); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Fields(out.String())[1] + ".json"
	key, err := identity.DecodeDevTrustEntry(name, raw, "darwin")
	if err != nil || key.Publisher != publisher {
		t.Fatalf("entry %+v %v", key, err)
	}
	hash, ok := store.signable(key.PublicKey)
	if !ok || !strings.Contains(out.String(), "codesign -f -s "+hash+" --options runtime") {
		t.Fatalf("signable %q %v, output %q", hash, ok, out.String())
	}
	if err := exportDevKey(&out, store, publisher, "", entry); err == nil {
		t.Fatal("an existing entry file was overwritten")
	}
	if err := store.remove(key.PublicKey); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.signable(key.PublicKey); ok {
		t.Fatal("the identity stays after removal")
	}
}

// The elevated command keeps arguments with quotes and spaces whole.
func TestDarwinElevationQuoting(t *testing.T) {
	arg := `/Users/Ann Lee/it's "here".json`
	out, err := exec.Command("/bin/sh", "-c", "printf %s "+shellQuote(arg)).Output()
	if err != nil || string(out) != arg {
		t.Fatalf("%q %v", out, err)
	}
	if got := appleScriptEscape(`a"b\c`); got != `a\"b\\c` {
		t.Fatalf("%q", got)
	}
}

// --identity takes the existing signing identity of that name: dev trust
// makes no certificate, a failed export leaves the identity in place, and
// untrust would keep its key.
func TestDarwinDevKeyUsesTheExistingIdentity(t *testing.T) {
	kc := oaTestKeychain(t)
	store := darwinDevStore{keychain: kc}
	var tag [6]byte
	rand.Read(tag[:])
	name := "oa-test-" + hex.EncodeToString(tag[:])
	dir := t.TempDir()
	script := `set -eu
cd "$OA_DIR"
printf '[req]\ndistinguished_name=dn\n[dn]\n[v3]\nbasicConstraints=critical,CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,codeSigning\n' > ext.cnf
openssl req -x509 -newkey rsa:2048 -nodes -keyout k.pem -out c.pem -days 1 -subj "/CN=$OA_NAME" -extensions v3 -config ext.cnf 2>/dev/null
openssl pkcs12 -export -inkey k.pem -in c.pem -out id.p12 -passout pass:oa-test -legacy 2>/dev/null || openssl pkcs12 -export -inkey k.pem -in c.pem -out id.p12 -passout pass:oa-test
security import id.p12 -k "$OA_KC" -P oa-test -T /usr/bin/codesign >/dev/null
`
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", script)
	cmd.Env = append(os.Environ(), "OA_DIR="+dir, "OA_NAME="+name, "OA_KC="+kc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("no identity here: %v %s", err, out)
	}
	count := func() int {
		out, _ := exec.Command("/usr/bin/security", "find-certificate", "-a", "-p", kc).Output()
		return bytes.Count(out, []byte("BEGIN CERTIFICATE"))
	}
	before := count()
	public, made, err := store.create("oa-test-dev", name)
	if err != nil || made {
		t.Fatalf("existing identity: made=%v %v", made, err)
	}
	if count() != before {
		t.Fatal("--identity made a certificate")
	}
	if madeByDevTrust(public) {
		t.Fatal("an existing identity reads as one dev trust made")
	}
	existing := filepath.Join(t.TempDir(), "entry.json")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := exportDevKey(&bytes.Buffer{}, store, "oa-test-dev", name, existing); err == nil {
		t.Fatal("an existing entry file was overwritten")
	}
	if _, ok := store.signable(public); !ok {
		t.Fatal("a failed export deleted the existing identity")
	}
}
