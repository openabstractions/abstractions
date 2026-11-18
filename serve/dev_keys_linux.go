//go:build linux

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// linuxDevStore keeps development keys as files in folder: <key-id>.pem,
// the certificate, and <key-id>.key.pem, its private key (mode 0600), in a
// folder of mode 0700. A certificate brought with --identity is kept
// without a key; its key stays where the developer keeps it.
type linuxDevStore struct {
	folder string
}

func devStore() devKeyStore {
	folder, err := linuxDevSigningFolder()
	if err != nil {
		return nil
	}
	return linuxDevStore{folder: folder}
}

// linuxDevSigningFolder is dev-signing in the account's OA config folder,
// $XDG_CONFIG_HOME/openabstractions or ~/.config/openabstractions.
func linuxDevSigningFolder() (string, error) {
	roots, err := layout.Resolve(layout.Current())
	if err != nil {
		return "", err
	}
	return filepath.Join(roots.Config, "dev-signing"), nil
}

func devKeyID(public []byte) string {
	sum := sha256.Sum256(public)
	return hex.EncodeToString(sum[:])
}

func (s linuxDevStore) certPath(public []byte) string {
	return filepath.Join(s.folder, devKeyID(public)+".pem")
}

func (s linuxDevStore) keyPath(public []byte) string {
	return filepath.Join(s.folder, devKeyID(public)+".key.pem")
}

func (s linuxDevStore) create(publisher, identityName string) ([]byte, bool, error) {
	if err := os.MkdirAll(s.folder, 0o700); err != nil {
		return nil, false, err
	}
	if err := os.Chmod(s.folder, 0o700); err != nil {
		return nil, false, err
	}
	if identityName != "" {
		public, err := readCertificateFile(identityName)
		if err != nil {
			return nil, false, err
		}
		if err := writeNew(s.certPath(public), pemBlock("CERTIFICATE", public), 0o644); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}
		return public, false, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: publisher + devKeySubjectSuffix},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	public, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, false, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, false, err
	}
	if err := writeNew(s.keyPath(public), pemBlock("PRIVATE KEY", private), 0o600); err != nil {
		return nil, false, err
	}
	if err := writeNew(s.certPath(public), pemBlock("CERTIFICATE", public), 0o644); err != nil {
		os.Remove(s.keyPath(public))
		return nil, false, err
	}
	return public, true, nil
}

// readCertificateFile reads one certificate, PEM or DER, from path.
func readCertificateFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if block, _ := pem.Decode(raw); block != nil {
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("%s holds a %s, want a certificate", path, block.Type)
		}
		raw = block.Bytes
	}
	if _, err := x509.ParseCertificate(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return raw, nil
}

func pemBlock(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

// writeNew writes raw to the new file path with mode.
func writeNew(path string, raw []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(raw)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// signable is the certificate's path when the store holds it; the
// signing line names the store's key when it has one.
func (s linuxDevStore) signable(public []byte) (string, bool) {
	path := s.certPath(public)
	if _, err := os.Stat(path); err != nil {
		return "", false
	}
	return path, true
}

func (s linuxDevStore) remove(public []byte) error {
	return errors.Join(ignoreMissing(os.Remove(s.keyPath(public))), ignoreMissing(os.Remove(s.certPath(public))))
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (linuxDevStore) signingLine(cert string) string {
	key := strings.TrimSuffix(cert, ".pem") + ".key.pem"
	if _, err := os.Stat(key); err != nil {
		key = "<your key.pem>"
	}
	return "openssl cms -sign -binary -md sha256 -outform DER -in <file> -signer " + shellQuote(cert) + " -inkey " + shellQuote(key) + " -out <file>.p7s"
}

// devPkexec is the pkexec program elevateSelf uses; tests replace it.
var devPkexec = func() (string, error) {
	const pkexec = "/usr/bin/pkexec"
	if _, err := os.Stat(pkexec); err != nil {
		return "", err
	}
	return pkexec, nil
}

// devSelf is this program's path; tests replace it.
var devSelf = os.Executable

// writableChain reports the first of program and its folders up to the
// root that this account can write, or "". A path the account owns counts
// as writable whatever its mode, since the owner can change the mode.
func writableChain(program string) string {
	uid := uint32(os.Getuid())
	for p := filepath.Clean(program); ; p = filepath.Dir(p) {
		var st unix.Stat_t
		if unix.Access(p, unix.W_OK) == nil || (unix.Lstat(p, &st) == nil && st.Uid == uid) {
			return p
		}
		if p == filepath.Dir(p) {
			return ""
		}
	}
}

// elevateSelf runs this program with args as root through /usr/bin/pkexec
// and waits for it. Without pkexec, or when this account can write the
// program or one of its folders, it runs nothing and names an installation
// owned by root as the way to run the step; without pkexec it prints the
// sudo line that does the same.
func elevateSelf(args []string) error {
	self, err := devSelf()
	if err != nil {
		return err
	}
	quoted := make([]string, 0, len(args)+1)
	for _, a := range append([]string{self}, args...) {
		quoted = append(quoted, shellQuote(a))
	}
	line := "sudo " + strings.Join(quoted, " ")
	if p := writableChain(self); p != "" {
		return fmt.Errorf("this account can write %s, so the step does not run as root from this copy of OpenAbstractions; run it from an installation owned by root", p)
	}
	pkexec, err := devPkexec()
	if err != nil {
		return fmt.Errorf("/usr/bin/pkexec is not installed: run %s", line)
	}
	cmd := exec.Command(pkexec, append([]string{self}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127) {
			return errors.New("administrator approval was declined")
		}
		return fmt.Errorf("the elevated step failed: %w", err)
	}
	return nil
}
