package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// devUsage is the help of openabstractions dev.
const devUsage = `Usage: openabstractions dev trust --publisher <name> [--identity <name>] [--entry-file <path>]
       openabstractions dev trust --list [--json]
       openabstractions dev trust --rotate <key-id>
       openabstractions dev untrust <key-id>
       openabstractions dev write-entry <path> [--sha256 <hex>]

Development keys sign your builds so they keep their permissions across
rebuilds. Trusting, rotating and removing a key asks for administrator
approval once. With --entry-file, trust makes the key and writes its entry
to that file with no approval; an administrator on the machine that trusts
the key runs openabstractions dev write-entry <path>.`

// The dev command's exit statuses.
const (
	devExitDone    = 0
	devExitRefused = 1
	devExitUsage   = 2
)

// devKeyStore is this account's store of development signing keys.
type devKeyStore interface {
	// create makes a new key for publisher, or with identityName uses the
	// existing signing identity of that name, and returns its public key
	// bytes and whether it made the key.
	create(publisher, identityName string) (public []byte, made bool, err error)
	// signable reports whether this account holds the private key of the
	// public key, and the platform's signing handle for it.
	signable(public []byte) (handle string, ok bool)
	// remove deletes the private key of the public key from the store.
	remove(public []byte) error
	// signingLine is the command that signs a file with the key.
	signingLine(handle string) string
}

// devElevate runs this program elevated with args and waits for its exit
// status. Tests replace it.
var devElevate = elevateSelf

// devCommand runs openabstractions dev and returns its exit status.
func devCommand(args []string, stdout, stderr io.Writer) int {
	refuse := func(err error) int {
		fmt.Fprintln(stderr, "openabstractions dev:", err)
		return devExitRefused
	}
	usage := func(problem string) int {
		fmt.Fprintln(stderr, "openabstractions dev:", problem)
		fmt.Fprintln(stderr, devUsage)
		return devExitUsage
	}
	switch {
	case (len(args) == 2 || len(args) == 4 && args[2] == "--sha256") && args[0] == "write-entry":
		return devResult(writeEntryCommand(devTrustFolder(), args[1:], stdout), stderr)
	case len(args) == 2 && args[0] == "remove-entry":
		return devResult(removeDevTrustEntry(devTrustFolder(), args[1]), stderr)
	case len(args) >= 2 && args[0] == "trust" && args[1] == "--list":
		if len(args) > 3 || len(args) == 3 && args[2] != "--json" {
			return usage("--list takes only --json")
		}
		keys, err := identity.ReadDevTrust(devTrustFolder())
		if err != nil {
			return refuse(err)
		}
		return devResult(printDevKeys(stdout, keys, devStore(), len(args) == 3), stderr)
	}
	if runtime.GOOS == "linux" && len(args) > 0 && (args[0] == "trust" || args[0] == "untrust") {
		fmt.Fprintln(stdout, "Linux development builds keep their permissions by path until Linux signatures arrive; nothing to do.")
		return devExitDone
	}
	store := devStore()
	if store == nil {
		return refuse(fmt.Errorf("development keys are not available on %s", runtime.GOOS))
	}
	switch {
	case len(args) >= 3 && args[0] == "trust" && args[1] == "--publisher":
		identityName, entryFile := "", ""
		for rest := args[3:]; len(rest) > 0; rest = rest[2:] {
			switch {
			case len(rest) >= 2 && rest[0] == "--identity" && runtime.GOOS == "darwin" && identityName == "":
				identityName = rest[1]
			case len(rest) >= 2 && rest[0] == "--entry-file" && filepath.IsAbs(rest[1]) && entryFile == "":
				entryFile = rest[1]
			default:
				return usage("trust --publisher takes a name, --entry-file <absolute path>, and on macOS --identity <name>")
			}
		}
		if entryFile != "" {
			return devResult(exportDevKey(stdout, store, args[2], identityName, entryFile), stderr)
		}
		return devResult(trustDevKey(stdout, store, args[2], identityName), stderr)
	case len(args) == 3 && args[0] == "trust" && args[1] == "--rotate":
		key, err := findDevKey(args[2])
		if err != nil {
			return refuse(err)
		}
		if err := trustDevKey(stdout, store, key.Publisher, ""); err != nil {
			return refuse(err)
		}
		return devResult(untrustDevKey(stdout, store, key), stderr)
	case len(args) == 2 && args[0] == "untrust":
		key, err := findDevKey(args[1])
		if err != nil {
			return refuse(err)
		}
		return devResult(untrustDevKey(stdout, store, key), stderr)
	}
	return usage("unknown command")
}

func devResult(err error, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintln(stderr, "openabstractions dev:", err)
		return devExitRefused
	}
	return devExitDone
}

// exportDevKey makes a key for publisher in this account's store and
// writes its entry to path for a later write-entry, changing no trust list.
func exportDevKey(stdout io.Writer, store devKeyStore, publisher, identityName, path string) error {
	public, name, raw, undo, err := makeDevKey(store, publisher, identityName)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		undo()
		return fmt.Errorf("the entry file must be new: %w", err)
	}
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		os.Remove(path)
		undo()
		return err
	}
	fmt.Fprintf(stdout, "made     %s  %s  entry %s\n", strings.TrimSuffix(name, ".json"), publisher, path)
	if handle, ok := store.signable(public); ok {
		fmt.Fprintln(stdout, "sign with:", store.signingLine(handle))
	}
	return nil
}

// makeDevKey makes a key for publisher, or takes the existing identity
// identityName, and encodes its entry. undo deletes the key when this call
// made it, and leaves an existing identity in place.
func makeDevKey(store devKeyStore, publisher, identityName string) (public []byte, name string, raw []byte, undo func(), err error) {
	public, made, err := store.create(publisher, identityName)
	if err != nil {
		return nil, "", nil, nil, err
	}
	undo = func() {
		if made {
			_ = store.remove(public)
		}
	}
	name, raw, err = identity.EncodeDevTrustEntry(identity.DevKey{Platform: runtime.GOOS, PublicKey: public, Publisher: publisher,
		Created: time.Now().UTC().Truncate(time.Second), CreatedBy: devAccount()})
	if err != nil {
		undo()
		return nil, "", nil, nil, err
	}
	return public, name, raw, undo, nil
}

// trustDevKey makes a key for publisher in this account's store, has the
// elevated step write its entry and prints the key id and signing line.
func trustDevKey(stdout io.Writer, store devKeyStore, publisher, identityName string) error {
	public, name, raw, undo, err := makeDevKey(store, publisher, identityName)
	if err != nil {
		return err
	}
	tmp, err := accountTmp()
	if err != nil {
		undo()
		return err
	}
	handover, err := os.CreateTemp(tmp, "oa-dev-entry-*.json")
	if err != nil {
		undo()
		return err
	}
	_, writeErr := handover.Write(raw)
	closeErr := handover.Close()
	defer os.Remove(handover.Name())
	if err := errors.Join(writeErr, closeErr); err != nil {
		undo()
		return err
	}
	sum := sha256.Sum256(raw)
	if err := devElevate([]string{"dev", "write-entry", handover.Name(), "--sha256", hex.EncodeToString(sum[:])}); err != nil {
		undo()
		return fmt.Errorf("the trust list was not changed: %w", err)
	}
	id := strings.TrimSuffix(name, ".json")
	fmt.Fprintf(stdout, "trusted  %s  %s\n", id, publisher)
	if handle, ok := store.signable(public); ok {
		fmt.Fprintln(stdout, "sign with:", store.signingLine(handle))
	}
	return nil
}

// untrustDevKey has the elevated step remove key's entry, then deletes its
// private key when this account holds it.
func untrustDevKey(stdout io.Writer, store devKeyStore, key identity.DevKey) error {
	if err := devElevate([]string{"dev", "remove-entry", key.KeyID}); err != nil {
		return fmt.Errorf("the trust list was not changed: %w", err)
	}
	if _, ok := store.signable(key.PublicKey); ok && madeByDevTrust(key.PublicKey) {
		if err := store.remove(key.PublicKey); err != nil {
			return fmt.Errorf("the entry left, but the private key stays in your store: %w", err)
		}
	}
	fmt.Fprintf(stdout, "removed  %s  %s\n", key.KeyID, key.Publisher)
	return nil
}

// devKeySubjectSuffix ends the common name of every certificate dev trust
// makes.
const devKeySubjectSuffix = " (OpenAbstractions development)"

// madeByDevTrust reports a certificate dev trust made, whose key untrust
// deletes. A signing identity the developer brought with --identity stays.
func madeByDevTrust(public []byte) bool {
	cert, err := x509.ParseCertificate(public)
	return err == nil && strings.HasSuffix(cert.Subject.CommonName, devKeySubjectSuffix)
}

var devKeyPrefix = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// findDevKey is the listed entry whose key id is id or starts with it.
func findDevKey(id string) (identity.DevKey, error) {
	if !devKeyPrefix.MatchString(id) {
		return identity.DevKey{}, fmt.Errorf("%q is not a key id or a prefix of at least 8 hex digits", id)
	}
	keys, err := identity.ReadDevTrust(devTrustFolder())
	if err != nil {
		return identity.DevKey{}, err
	}
	var found []identity.DevKey
	for _, key := range keys {
		if strings.HasPrefix(key.KeyID, id) {
			found = append(found, key)
		}
	}
	switch len(found) {
	case 0:
		return identity.DevKey{}, fmt.Errorf("no development key %s", id)
	case 1:
		return found[0], nil
	}
	return identity.DevKey{}, fmt.Errorf("%s names %d keys; give more digits", id, len(found))
}

// devListedKey is one key of dev trust --list --json.
type devListedKey struct {
	KeyID      string `json:"key_id"`
	Publisher  string `json:"publisher"`
	Created    string `json:"created"`
	Platform   string `json:"platform"`
	Signable   bool   `json:"signable"`
	Thumbprint string `json:"thumbprint,omitempty"`
	Identity   string `json:"identity,omitempty"`
}

// printDevKeys prints the list, newest first: one line per key, or the
// {format, keys} object.
func printDevKeys(stdout io.Writer, keys []identity.DevKey, store devKeyStore, asJSON bool) error {
	slices.SortStableFunc(keys, func(a, b identity.DevKey) int { return b.Created.Compare(a.Created) })
	if !asJSON {
		if len(keys) == 0 {
			_, err := fmt.Fprintln(stdout, "no development keys")
			return err
		}
		for _, key := range keys {
			if _, err := fmt.Fprintf(stdout, "%s  %s  %s\n", key.KeyID, key.Publisher, key.Created.Format(time.RFC3339)); err != nil {
				return err
			}
		}
		return nil
	}
	out := struct {
		Format int            `json:"format"`
		Keys   []devListedKey `json:"keys"`
	}{Format: 1, Keys: []devListedKey{}}
	for _, key := range keys {
		listed := devListedKey{KeyID: key.KeyID, Publisher: key.Publisher, Created: key.Created.Format(time.RFC3339), Platform: key.Platform}
		if store != nil {
			if handle, ok := store.signable(key.PublicKey); ok {
				listed.Signable = true
				if runtime.GOOS == "darwin" {
					listed.Identity = handle
				} else {
					listed.Thumbprint = handle
				}
			}
		}
		out.Keys = append(out.Keys, listed)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, string(raw))
	return err
}

// writeEntryCommand runs write-entry <path> [--sha256 <hex>] into folder
// and prints the key id, publisher and created_by it wrote.
func writeEntryCommand(folder string, args []string, stdout io.Writer) error {
	want := ""
	if len(args) == 3 {
		want = args[2]
	}
	key, err := writeDevTrustEntry(folder, args[0], want)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "trusted  %s  %s  created by %s\n", key.KeyID, key.Publisher, key.CreatedBy)
	return err
}

// writeDevTrustEntry is the write-entry step an administrator runs. It
// reads the entry file once through a handle that refuses a link, at most
// one entry's size; checks its SHA-256 against want when want is given;
// validates it as data; writes it into the list folder, which it makes
// administrator-only; and only then deletes the file through the same
// handle. It returns the entry it wrote.
func writeDevTrustEntry(folder, handover, want string) (identity.DevKey, error) {
	if folder == "" {
		return identity.DevKey{}, errors.New("the trust list folder is unknown")
	}
	if !filepath.IsAbs(handover) {
		return identity.DevKey{}, errors.New("the entry file must be an absolute path")
	}
	var key identity.DevKey
	err := consumeDevHandover(handover, func(raw []byte) error {
		if len(raw) > identity.MaxDevTrustEntryBytes {
			return errors.New("the entry is larger than 16 KiB")
		}
		if want != "" {
			sum := sha256.Sum256(raw)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
				return errors.New("the entry file is not the one trust wrote")
			}
		}
		var err error
		key, err = storeDevTrustEntry(folder, raw)
		return err
	})
	return key, err
}

func storeDevTrustEntry(folder string, raw []byte) (identity.DevKey, error) {
	var probe struct {
		KeyID string `json:"key_id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || !devKeyPrefix.MatchString(probe.KeyID) || len(probe.KeyID) != 64 {
		return identity.DevKey{}, errors.New("the entry names no key id")
	}
	name := probe.KeyID + ".json"
	key, err := identity.DecodeDevTrustEntry(name, raw, runtime.GOOS)
	if err != nil {
		return identity.DevKey{}, err
	}
	release, err := ensureDevTrustFolder(folder)
	if err != nil {
		return identity.DevKey{}, err
	}
	defer release()
	path := filepath.Join(folder, name)
	if err := rawcas.ReplaceLimit(path, identity.MaxDevTrustEntryBytes, raw); err != nil {
		return identity.DevKey{}, err
	}
	// Every account reads the list; only administrators write it.
	if err := os.Chmod(path, 0o644); err != nil {
		return identity.DevKey{}, err
	}
	return key, nil
}

// removeDevTrustEntry is the elevated remove-entry step: it removes the
// entry of the full key id id.
func removeDevTrustEntry(folder, id string) error {
	if folder == "" || len(id) != 64 || !devKeyPrefix.MatchString(id) {
		return errors.New("remove-entry takes a full key id")
	}
	if _, err := os.Lstat(folder); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	release, err := holdDevTrustFolder(folder)
	if err != nil {
		return err
	}
	defer release()
	err = os.Remove(filepath.Join(folder, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// accountTmp is OA's temporary folder for this account, made owner-only.
func accountTmp() (string, error) {
	platform := layout.Current()
	roots, err := layout.Resolve(platform)
	if err != nil {
		return "", err
	}
	return layout.EnsureTmp(roots, platform)
}
