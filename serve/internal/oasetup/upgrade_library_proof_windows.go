package oasetup

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// Keep this separate from exclusion.json for installed v1 activation readers.
// A durable intent precedes each rename. A commit marker lets later upgrades
// retire a still-mapped original after its client exits.
type UpgradeLibraryProof struct {
	Version   int               `json:"version"`
	Scope     string            `json:"scope"`
	Record    string            `json:"record"`
	Installer ProcessIdentity   `json:"installer"`
	Mover     ProcessIdentity   `json:"mover"`
	Begun     time.Time         `json:"begun"`
	Tools     string            `json:"tools"`
	Aside     string            `json:"aside"`
	Libraries map[string]string `json:"libraries"`
	Committed bool              `json:"committed,omitempty"`
}

type UpgradeLibraryLedger struct {
	Env   ExclusionEnv
	Scope string
	Path  string
}

func validUpgradeAsideRecord(record string) bool {
	pid, stamp, ok := strings.Cut(record, "-")
	p, pidErr := strconv.ParseUint(pid, 10, 32)
	n, stampErr := strconv.ParseInt(stamp, 10, 64)
	return ok && p != 0 && pidErr == nil && stampErr == nil && fmt.Sprintf("%d-%d", p, n) == record
}

func (l UpgradeLibraryLedger) ProofPath(record string) (string, error) {
	if !validUpgradeAsideRecord(record) {
		return "", errors.New("invalid upgrade library record name")
	}
	return filepath.Join(filepath.Dir(l.Path), "libraries-"+record+".json"), nil
}

func (l UpgradeLibraryLedger) Load(record string) (*UpgradeLibraryProof, error) {
	path, err := l.ProofPath(record)
	if err != nil {
		return nil, err
	}
	data, err := l.Env.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("upgrade library proof is too large")
	}
	if err := l.Env.Trusted(path, l.Scope); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var proof UpgradeLibraryProof
	if err := decoder.Decode(&proof); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("upgrade library proof has trailing data")
	}
	if proof.Version != 1 || proof.Scope != l.Scope || proof.Record != record || proof.Installer.PID == 0 ||
		proof.Installer.Created < 0 || proof.Mover.PID == 0 || proof.Mover.Created <= 0 || proof.Begun.IsZero() || fmt.Sprintf("%d-%d", proof.Installer.PID, proof.Begun.UnixNano()) != record || proof.Tools == "" || proof.Aside == "" || len(proof.Libraries) == 0 {
		return nil, errors.New("invalid upgrade library proof")
	}
	for name, key := range proof.Libraries {
		if !isUpgradeAsideLibrary(name) || key == "" {
			return nil, errors.New("invalid upgrade library entry in proof")
		}
	}
	return &proof, nil
}

func (l UpgradeLibraryLedger) Store(proof *UpgradeLibraryProof) error {
	path, err := l.ProofPath(proof.Record)
	if err != nil {
		return err
	}
	data, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	return l.Env.WriteUpgradeSidecar(path, l.Scope, data)
}

func (l UpgradeLibraryLedger) recordMove(record *UpgradeExclusion, mover ProcessIdentity, tools, aside, name, key string) error {
	nameOfRecord := UpgradeAsideName(record)
	proof, err := l.Load(nameOfRecord)
	if err != nil {
		return err
	}
	if proof == nil {
		proof = &UpgradeLibraryProof{
			Version: 1, Scope: l.Scope, Record: nameOfRecord, Installer: record.Installer, Mover: mover, Begun: record.Begun, Tools: tools, Aside: aside,
			Libraries: make(map[string]string),
		}
	}
	if proof.Installer != record.Installer || proof.Mover != mover || !proof.Begun.Equal(record.Begun) || proof.Tools != tools || proof.Aside != aside || proof.Committed {
		return errors.New("upgrade library directories changed after recording custody")
	}
	if existing := proof.Libraries[name]; existing != "" && existing != key {
		return errors.New("upgrade library changed after recording custody")
	}
	proof.Libraries[name] = key
	return l.Store(proof)
}

func (l UpgradeLibraryLedger) remove(record string) {
	path, err := l.ProofPath(record)
	if err == nil {
		// Best effort after an empty transaction directory was cleaned up.
		_ = l.Env.Remove(path)
	}
}

func (p UpgradeLibraryProof) matchDirectories(tools, aside *os.File) error {
	toolsKey, err := fileid.FileKeyOf(tools)
	if err != nil {
		return err
	}
	asideKey, err := fileid.FileKeyOf(aside)
	if err != nil {
		return err
	}
	if p.Tools != toolsKey || p.Aside != asideKey {
		return errors.New("upgrade library custody directories changed")
	}
	return nil
}

func (l UpgradeLibraryLedger) ownsDirectories(toolsPath string, aside *os.File) bool {
	proof, err := l.Load(filepath.Base(aside.Name()))
	if err != nil || proof == nil {
		return false
	}
	tools, release, err := HoldUpgradeDirectory(toolsPath)
	if err != nil {
		return false
	}
	defer release()
	return proof.matchDirectories(tools, aside) == nil
}

// Runtime rollback needs to prove the old DLLs are back before it can start
// either runtime program. A retained v1 intent is not an empty transaction.
func (l UpgradeLibraryLedger) checkRollbackLibraries(record *UpgradeExclusion, mover ProcessIdentity) (func() error, error) {
	name := UpgradeAsideName(record)
	proof, err := l.Load(name)
	if err != nil || proof != nil && (proof.Installer != record.Installer || proof.Mover != mover ||
		!proof.Begun.Equal(record.Begun) || proof.Committed) {
		return nil, errors.New("the current staged library record could not be verified for rollback")
	}
	var restored string
	digests := make(map[string][sha256.Size]byte)
	for _, folder := range record.Folders {
		path := filepath.Join(UpgradeAsideRoot(folder), name)
		aside, release, err := HoldUpgradeDirectory(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, errors.New("a rollback library staging folder could not be verified")
		}
		if proof == nil || restored != "" {
			release()
			return nil, errors.New("a rollback library staging folder has no exact record")
		}
		toolsPath := filepath.Join(folder, "tools")
		err = proof.checkRollbackLibraryFiles(toolsPath, aside, digests)
		release()
		if err != nil {
			return nil, err
		}
		restored = toolsPath
	}
	if proof == nil {
		return nil, nil
	}
	if restored == "" {
		return nil, errors.New("the recorded rollback library staging folder is missing")
	}
	return func() error {
		remaining, err := l.Load(name)
		if err != nil || remaining != nil {
			return errors.New("the rollback library record is still unsettled")
		}
		if _, err := os.Lstat(filepath.Join(restored, UpgradeAsideFolder, name)); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("the rollback library staging folder is still unsettled")
		}
		return proof.checkRollbackLibraryFiles(restored, nil, digests)
	}, nil
}

// With the aside folder held, digests receives each staged library's bytes.
// Without it, a restored library passes by its recorded file identity or, when
// Windows Installer has put the same bytes back as a new file, by that digest.
func (p UpgradeLibraryProof) checkRollbackLibraryFiles(toolsPath string, aside *os.File, digests map[string][sha256.Size]byte) error {
	tools, release, err := HoldUpgradeDirectory(toolsPath)
	if err != nil {
		return errors.New("the rollback library tools folder could not be verified")
	}
	defer release()
	key, err := fileid.FileKeyOf(tools)
	if err != nil || key != p.Tools || aside != nil && p.matchDirectories(tools, aside) != nil {
		return errors.New("the rollback library custody directories changed")
	}
	for _, name := range UpgradeAsideLibraries {
		expected, exists := p.Libraries[name]
		if !exists {
			continue
		}
		if err := checkRollbackLibraryOccurrence(name, expected, tools, aside, digests); err != nil {
			return fmt.Errorf("%s could not be verified for rollback", name)
		}
	}
	return nil
}

func checkRollbackLibraryOccurrence(name, expected string, tools, aside *os.File, digests map[string][sha256.Size]byte) error {
	var held *os.File
	err := fs.ErrNotExist
	if aside != nil {
		held, err = OpenUpgradeFile(filepath.Join(aside.Name(), name), windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
		if err == nil {
			if raw, readErr := io.ReadAll(held); readErr == nil {
				digests[name] = sha256.Sum256(raw)
			}
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		held, err = openUpgradeLibrary(filepath.Join(tools.Name(), name), windows.FILE_READ_ATTRIBUTES)
	}
	if err != nil {
		return err
	}
	actual, err := fileid.FileKeyOf(held)
	if actual != expected && aside == nil && err == nil {
		if want, ok := digests[name]; ok && sameRollbackLibraryDigest(held, want) {
			return held.Close()
		}
	}
	if actual != expected {
		err = errors.Join(err, errors.New("rollback library occurrence changed"))
	}
	return errors.Join(err, held.Close())
}

// Upgrade activation may ignore an unverifiable holder after its deadline.
// Recovering its displaced DLLs requires affirmative evidence of process exit.
func UpgradeInstallerEnded(holder ProcessIdentity) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, holder.PID)
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	if holder.Created != 0 {
		if created, err := HandleCreated(h); err == nil && created != holder.Created {
			return true
		}
	}
	state, err := windows.WaitForSingleObject(h, 0)
	return err == nil && state == windows.WAIT_OBJECT_0
}

func sameRollbackLibraryDigest(path *os.File, want [sha256.Size]byte) bool {
	file, err := OpenUpgradeFile(path.Name(), windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return false
	}
	defer file.Close()
	if key, err := fileid.FileKeyOf(file); err != nil {
		return false
	} else if heldKey, err := fileid.FileKeyOf(path); err != nil || key != heldKey {
		return false
	}
	raw, err := io.ReadAll(file)
	return err == nil && sha256.Sum256(raw) == want
}
