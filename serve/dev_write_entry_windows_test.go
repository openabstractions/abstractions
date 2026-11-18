//go:build windows

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// testDevEntry is a valid Windows entry for a new self-signed
// code-signing certificate, written new at a file in a fresh folder.
func testDevEntry(t *testing.T) (path string, raw []byte, key identity.DevKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fixture (OpenAbstractions development)"},
		NotBefore: time.Now().Add(-certificateMargin), NotAfter: time.Now().Add(certificateMargin),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	key = identity.DevKey{Platform: "windows", PublicKey: der, Publisher: "openabstractions-release",
		Created: time.Now().UTC().Round(0).Truncate(entryPrecision), CreatedBy: "S-1-5-21-1-2-3-1001"}
	name, raw, err := identity.EncodeDevTrustEntry(key)
	if err != nil {
		t.Fatal(err)
	}
	key.KeyID = strings.TrimSuffix(name, ".json")
	path = filepath.Join(t.TempDir(), "entry.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, raw, key
}

func testListFolder(t *testing.T) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "dev-trust")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := devTrustFolderCheck
	devTrustFolderCheck = func(string) error { return nil }
	t.Cleanup(func() { devTrustFolderCheck = saved })
	return folder
}

// write-entry with --sha256 refuses a file whose bytes differ from what
// trust wrote, and keeps it; the matching file is written and deleted.
func TestWriteEntryChecksTheHashTrustWrote(t *testing.T) {
	path, raw, _ := testDevEntry(t)
	folder := testListFolder(t)
	if _, err := writeDevTrustEntry(folder, path, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "not the one trust wrote") {
		t.Fatalf("a different hash: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a refused entry file was deleted: %v", err)
	}
	sum := sha256.Sum256(raw)
	if _, err := writeDevTrustEntry(folder, path, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the written entry file stays: %v", err)
	}
}

// An entry that fails validation stays where it was.
func TestWriteEntryKeepsAnInvalidFile(t *testing.T) {
	path, raw, _ := testDevEntry(t)
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("openabstractions-release"), []byte("-bad-"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDevTrustEntry(testListFolder(t), path, ""); err == nil {
		t.Fatal("an invalid entry was written")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("an invalid entry file was deleted: %v", err)
	}
}

// write-entry refuses a file with a second name, as a hard link to
// another file gives it.
func TestWriteEntryRefusesALink(t *testing.T) {
	path, _, _ := testDevEntry(t)
	link := filepath.Join(filepath.Dir(path), "link.json")
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDevTrustEntry(testListFolder(t), link, ""); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a linked entry file: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the link target was deleted: %v", err)
	}
}

// write-entry prints the key id, publisher and created_by it wrote.
func TestWriteEntryPrintsWhatItWrote(t *testing.T) {
	path, _, key := testDevEntry(t)
	var out bytes.Buffer
	if err := writeEntryCommand(testListFolder(t), []string{path}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{key.KeyID, key.Publisher, key.CreatedBy} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output %q lacks %q", out.String(), want)
		}
	}
}

// trust --entry-file refuses a path that exists.
func TestEntryFileMustBeNew(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "entry.json")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &fakeDevStore{}
	if err := exportDevKey(&bytes.Buffer{}, store, "openabstractions-release", "", existing); err == nil {
		t.Fatal("an existing entry file was overwritten")
	}
	if data, _ := os.ReadFile(existing); string(data) != "keep" || !store.removed {
		t.Fatalf("file %q, key removed %v", data, store.removed)
	}
}

// A list folder another account made, which fails the administrator-only
// check, is repaired or refused; write-entry never writes into it as it is.
func TestWriteEntryRepairsOrRefusesAUserFolder(t *testing.T) {
	path, _, key := testDevEntry(t)
	folder := filepath.Join(t.TempDir(), "dev-trust")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := writeDevTrustEntry(folder, path, "")
	if err == nil {
		if check := devTrustFolderCheck(folder); check != nil {
			t.Fatalf("written into a folder that fails the check: %v", check)
		}
		return
	}
	if _, statErr := os.Stat(filepath.Join(folder, key.KeyID+".json")); !os.IsNotExist(statErr) || !strings.Contains(err.Error(), "administrator-only") {
		t.Fatalf("refusal %v, entry %v", err, statErr)
	}
}

// A list folder name that is a junction is refused, and the folder it
// points to keeps its owner and DACL.
func TestWriteEntryRefusesAJunctionedFolder(t *testing.T) {
	path, _, key := testDevEntry(t)
	base := t.TempDir()
	target := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(base, "dev-trust")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", folder, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(folder) })
	before, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	_, err = writeDevTrustEntry(folder, path, "")
	if err == nil || !strings.Contains(err.Error(), "junction") {
		t.Fatalf("a junctioned list folder: %v", err)
	}
	after, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatalf("the junction's target was re-permissioned: %s -> %s", before, after)
	}
	if _, err := os.Stat(filepath.Join(target, key.KeyID+".json")); !os.IsNotExist(err) {
		t.Fatalf("an entry was written through the junction: %v", err)
	}
}

// The elevated step's command line keeps a path with spaces whole.
func TestElevationParametersKeepSpaces(t *testing.T) {
	args := []string{"dev", "write-entry", `C:\Users\Ann Lee\AppData\Local\Temp\oa-dev-entry-1.json`, "--sha256", "ab"}
	got, err := windows.DecomposeCommandLine("x.exe " + elevationParameters(args))
	if err != nil || len(got) != len(args)+1 || got[3] != args[2] {
		t.Fatalf("%q %v", got, err)
	}
}

type fakeDevStore struct{ removed bool }

func (s *fakeDevStore) create(string, string) ([]byte, bool, error) {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Fake"},
		NotBefore: time.Now().Add(-certificateMargin), NotAfter: time.Now().Add(certificateMargin), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	return der, true, err
}
func (s *fakeDevStore) signable([]byte) (string, bool) { return "", false }
func (s *fakeDevStore) remove([]byte) error            { s.removed = true; return nil }
func (s *fakeDevStore) signingLine(string) string      { return "" }

// certificateMargin is how far a test certificate's validity reaches either
// side of now; it is a validity period and limits no wait.
const certificateMargin = 60 * time.Minute

// entryPrecision is the precision of an entry's created time.
const entryPrecision = 1000 * time.Millisecond

// write-entry refuses an entry reached through a junction in a folder
// above it, and leaves the file.
func TestWriteEntryRefusesAJunctionAbove(t *testing.T) {
	path, _, _ := testDevEntry(t)
	junction := filepath.Join(t.TempDir(), "through")
	if out, err := exec.CommandContext(t.Context(), "cmd.exe", "/c", "mklink", "/J", junction, filepath.Dir(path)).CombinedOutput(); err != nil {
		t.Skipf("no junction here: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(junction) })
	via := filepath.Join(junction, filepath.Base(path))
	if _, err := writeDevTrustEntry(testListFolder(t), via, ""); err == nil || !strings.Contains(err.Error(), "junction") {
		t.Fatalf("an entry through a junction: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the entry behind the junction was deleted: %v", err)
	}
}

// A junction among the list folder's parents, here ProgramData's
// OpenAbstractions folder pointing into another account's folder, is
// refused before anything is created, repaired or written: no list folder
// is created there, and the other folder's dev-trust gets no entry and
// keeps its security.
func TestWriteEntryRefusesAJunctionedListParent(t *testing.T) {
	path, _, _ := testDevEntry(t)
	root := t.TempDir()
	victim := filepath.Join(root, "other-account")
	if err := os.MkdirAll(filepath.Join(victim, "dev-trust"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := folderSDDL(t, filepath.Join(victim, "dev-trust"))
	unmade := filepath.Join(victim, "dev-trust-new")
	programData := filepath.Join(root, "ProgramData")
	if err := os.Mkdir(programData, 0o700); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(programData, "OpenAbstractions")
	if out, err := exec.CommandContext(t.Context(), "cmd.exe", "/c", "mklink", "/J", junction, victim).CombinedOutput(); err != nil {
		t.Skipf("no junction here: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(junction) })
	saved := devTrustFolderCheck
	devTrustFolderCheck = func(string) error { return errors.New("not administrator-only") }
	t.Cleanup(func() { devTrustFolderCheck = saved })
	if _, err := writeDevTrustEntry(filepath.Join(junction, "dev-trust"), path, ""); err == nil || !strings.Contains(err.Error(), "junction") {
		t.Fatalf("a list folder under a junction: %v", err)
	}
	if _, err := writeDevTrustEntry(filepath.Join(junction, "dev-trust-new"), path, ""); err == nil || !strings.Contains(err.Error(), "junction") {
		t.Fatalf("a new list folder under a junction: %v", err)
	}
	if _, err := os.Lstat(unmade); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a list folder was created through the junction: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(victim, "dev-trust")); len(entries) != 0 {
		t.Fatalf("the other folder got %d entries", len(entries))
	}
	if after := folderSDDL(t, filepath.Join(victim, "dev-trust")); after != before {
		t.Fatalf("the other folder's security changed:\n%s\n%s", before, after)
	}
}

func folderSDDL(t *testing.T, folder string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}
