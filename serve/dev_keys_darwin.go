//go:build darwin

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
)

// darwinDevStore keeps development keys in a keychain: the login keychain,
// or keychain when set. The private key is imported non-extractable.
type darwinDevStore struct {
	keychain string
}

func devStore() devKeyStore { return darwinDevStore{} }

// keychainArgs names the store's keychain to security, or none for the
// default keychain.
func (s darwinDevStore) keychainArgs() []string {
	if s.keychain == "" {
		return nil
	}
	return []string{s.keychain}
}

// devKeyScript makes a self-signed code-signing certificate valid for ten
// years with a new RSA key in $OA_DIR, as a PKCS#12 file protected by
// $OA_PASS. The subject comes from the environment, so no publisher text
// becomes script text.
const devKeyScript = `set -eu
cd "$OA_DIR"
printf '[req]\ndistinguished_name=dn\n[dn]\n[v3]\nbasicConstraints=critical,CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,codeSigning\n' > ext.cnf
/usr/bin/openssl req -x509 -newkey rsa:3072 -nodes -keyout k.pem -out c.pem -days 3650 -subj "/CN=$OA_SUBJECT" -extensions v3 -config ext.cnf 2>/dev/null
/usr/bin/openssl pkcs12 -export -inkey k.pem -in c.pem -out id.p12 -passout env:OA_PASS -legacy 2>/dev/null || /usr/bin/openssl pkcs12 -export -inkey k.pem -in c.pem -out id.p12 -passout env:OA_PASS
rm -f k.pem
`

func (s darwinDevStore) create(publisher, identityName string) ([]byte, bool, error) {
	if identityName != "" {
		der, err := s.existingIdentity(identityName)
		return der, false, err
	}
	subject := publisher + devKeySubjectSuffix
	if strings.ContainsAny(subject, "/\\\"=+,\n") {
		return nil, false, fmt.Errorf("%q cannot name a certificate", subject)
	}
	tmp, err := accountTmp()
	if err != nil {
		return nil, false, err
	}
	dir, err := os.MkdirTemp(tmp, "oa-dev-key-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	var pass [16]byte
	if _, err := rand.Read(pass[:]); err != nil {
		return nil, false, err
	}
	env := append(os.Environ(), "OA_DIR="+dir, "OA_SUBJECT="+subject, "OA_PASS="+hex.EncodeToString(pass[:]))
	cmd := exec.Command("/bin/bash", "-c", devKeyScript)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, false, fmt.Errorf("the key was not made: %w: %s", err, strings.TrimSpace(string(out)))
	}
	args := append([]string{"import", filepath.Join(dir, "id.p12"), "-x", "-f", "pkcs12", "-P", hex.EncodeToString(pass[:]), "-T", "/usr/bin/codesign"},
		keychainFlag(s.keychain)...)
	if out, err := exec.Command("/usr/bin/security", args...).CombinedOutput(); err != nil {
		return nil, false, fmt.Errorf("the key was not added to your keychain: %w: %s", err, strings.TrimSpace(string(out)))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "c.pem"))
	if err != nil {
		return nil, false, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, false, errors.New("the key was made but its certificate could not be read")
	}
	return block.Bytes, true, nil
}

// existingIdentity is the certificate of the one code-signing identity in
// the keychain whose certificate is named name. It refuses a name that
// matches no identity this account can sign with, or more than one.
func (s darwinDevStore) existingIdentity(name string) ([]byte, error) {
	args := append([]string{"find-certificate", "-a", "-c", name, "-p"}, s.keychainArgs()...)
	out, err := exec.Command("/usr/bin/security", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("no certificate named %q in your keychain", name)
	}
	var found [][]byte
	for rest := out; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if _, ok := s.signable(block.Bytes); ok {
			found = append(found, block.Bytes)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no signing identity named %q in your keychain", name)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%d signing identities are named %q; give the identity a unique name", len(found), name)
}

func keychainFlag(keychain string) []string {
	if keychain == "" {
		return nil
	}
	return []string{"-k", keychain}
}

// signable reports the certificate's SHA-1, the identity codesign takes,
// when the keychain holds a code-signing identity for it.
func (s darwinDevStore) signable(public []byte) (string, bool) {
	sum := sha1.Sum(public)
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	args := append([]string{"find-identity", "-p", "codesigning"}, s.keychainArgs()...)
	out, err := exec.Command("/usr/bin/security", args...).Output()
	if err != nil || !bytes.Contains(out, []byte(hash)) {
		return "", false
	}
	return hash, true
}

func (s darwinDevStore) remove(public []byte) error {
	hash, ok := s.signable(public)
	if !ok {
		return nil
	}
	args := append([]string{"delete-identity", "-Z", hash}, s.keychainArgs()...)
	if out, err := exec.Command("/usr/bin/security", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (darwinDevStore) signingLine(hash string) string {
	return "codesign -f -s " + hash + " --options runtime --timestamp=none <file>"
}

// ensureDevTrustFolder creates folder owned by root and writable only by
// it. A folder that fails the administrator-only check is given to
// root:wheel with mode 0755 and checked again; one that still fails is
// refused.
func ensureDevTrustFolder(folder string) (func(), error) {
	return func() {}, ensureDevTrustFolderDarwin(folder)
}

func holdDevTrustFolder(string) (func(), error) { return func() {}, nil }

func ensureDevTrustFolderDarwin(folder string) error {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	if devTrustFolderCheck(folder) == nil {
		return nil
	}
	if err := giveFolderToRoot(folder); err != nil {
		return fmt.Errorf("the trust list folder %s is not administrator-only and could not be repaired: %w", folder, err)
	}
	if err := devTrustFolderCheck(folder); err != nil {
		return fmt.Errorf("the trust list folder %s is not administrator-only: %w", folder, err)
	}
	return nil
}

// devTrustFolderCheck is the check the list reader applies to the folder.
// Tests replace it.
var devTrustFolderCheck = func(folder string) error {
	return trustedpath.CheckFolderWithin(folder, trustedpath.MachineOwners())
}

// elevateSelf runs this program with args as root through the macOS
// administrator prompt and waits for it.
func elevateSelf(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	quoted := []string{shellQuote(self)}
	for _, a := range args {
		quoted = append(quoted, shellQuote(a))
	}
	script := `do shell script "` + appleScriptEscape(strings.Join(quoted, " ")) + `" with administrator privileges`
	out, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		if bytes.Contains(out, []byte("-128")) {
			return errors.New("administrator approval was declined")
		}
		return fmt.Errorf("the elevated step failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// shellQuote is s as one POSIX shell word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// appleScriptEscape is s inside an AppleScript string literal.
func appleScriptEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}
