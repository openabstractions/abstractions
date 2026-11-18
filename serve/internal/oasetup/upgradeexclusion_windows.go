package oasetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

var ErrUpgradeInProgress = errors.New("an upgrade of this installation is in progress")

const (
	exclusionVersion  = 1
	ExclusionMaxBytes = 64 << 10
	// A holder whose identity cannot be read (access denied) is honoured for
	// at most this long after the record was written.
	ExclusionUnverifiedLimit = time.Hour
)

type ProcessIdentity struct {
	PID     uint32 `json:"pid"`
	Created int64  `json:"created"`
	Image   string `json:"image"`
}

type UpgradeExclusion struct {
	Version   int             `json:"version"`
	Scope     string          `json:"scope"`
	Folders   []string        `json:"folders"`
	Installer ProcessIdentity `json:"installer"`
	Begun     time.Time       `json:"begun"`
}

// Chain admission is separate so installed v1 activation readers keep decoding
// exclusion.json with their existing DisallowUnknownFields policy.
type UpgradeChain struct {
	Version int             `json:"version"`
	Scope   string          `json:"scope"`
	Token   string          `json:"token"`
	Holder  ProcessIdentity `json:"holder"`
}

func validUpgradeChain(token string) bool {
	if len(token) != 32 {
		return false
	}
	for _, c := range token {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func ChainPath(path string) string { return filepath.Join(filepath.Dir(path), "chain.json") }

func decodeUpgradeChain(data []byte) (*UpgradeChain, error) {
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("upgrade chain is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var chain UpgradeChain
	if err := decoder.Decode(&chain); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("upgrade chain has trailing data")
	}
	if chain.Version != 1 || (chain.Scope != "user" && chain.Scope != "machine") || !validUpgradeChain(chain.Token) || chain.Holder.PID == 0 || chain.Holder.Created < 0 {
		return nil, errors.New("invalid upgrade chain")
	}
	return &chain, nil
}

// upgradeRemoval states that the installer holding the exclusion removes the
// installation. It lives beside exclusion.json so installed readers keep
// decoding that record with their DisallowUnknownFields policy, and it
// decides nothing about activation.
type upgradeRemoval struct {
	Version int             `json:"version"`
	Scope   string          `json:"scope"`
	Holder  ProcessIdentity `json:"holder"`
}

// errRemovalInProgress is the clause start adds for a removal.
var errRemovalInProgress = errors.New("the installer is removing this installation")

func removalPath(path string) string { return filepath.Join(filepath.Dir(path), "removal.json") }

func decodeUpgradeRemoval(data []byte) (*upgradeRemoval, error) {
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("removal record is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var removal upgradeRemoval
	if err := decoder.Decode(&removal); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("removal record has trailing data")
	}
	if removal.Version != 1 || (removal.Scope != "user" && removal.Scope != "machine") || removal.Holder.PID == 0 || removal.Holder.Created < 0 {
		return nil, errors.New("invalid removal record")
	}
	return &removal, nil
}

// WriteRemoval writes removal.json; begin-removal writes it before the
// exclusion.
func (e ExclusionEnv) WriteRemoval(ctx context.Context, scope string, holder ProcessIdentity) error {
	path, err := e.Path(scope)
	if err != nil {
		return err
	}
	data, err := json.Marshal(upgradeRemoval{Version: 1, Scope: scope, Holder: holder})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if e.WriteContext != nil {
		err = e.WriteContext(ctx, removalPath(path), scope, data)
	} else {
		err = e.Write(removalPath(path), scope, data)
	}
	if err != nil {
		return fmt.Errorf("removal record stage=write scope=%s: %w", scope, err)
	}
	return nil
}

// removing reports a trusted removal record whose scope and holder match the
// live exclusion record. Any other record reads as an update.
func (e ExclusionEnv) removing(record *UpgradeExclusion) bool {
	path, err := e.Path(record.Scope)
	if err != nil {
		return false
	}
	path = removalPath(path)
	data, err := e.Read(path)
	if err != nil || e.Trusted(path, record.Scope) != nil {
		return false
	}
	removal, err := decodeUpgradeRemoval(data)
	return err == nil && removal.Scope == record.Scope && removal.Holder == record.Installer
}

func (e ExclusionEnv) MatchingChain(path, scope, token string, holder ProcessIdentity) bool {
	if !validUpgradeChain(token) {
		return false
	}
	path = ChainPath(path)
	data, err := e.Read(path)
	if err != nil || len(data) > ExclusionMaxBytes || e.Trusted(path, scope) != nil {
		return false
	}
	chain, err := decodeUpgradeChain(data)
	return err == nil && chain.Scope == scope && chain.Token == token && chain.Holder == holder
}

func DecodeExclusion(data []byte) (*UpgradeExclusion, error) {
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("upgrade exclusion record is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var record UpgradeExclusion
	if err := decoder.Decode(&record); err != nil {
		return nil, fmt.Errorf("upgrade exclusion record: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("upgrade exclusion record has trailing data")
	}
	if err := record.Validate(); err != nil {
		return nil, err
	}
	return &record, nil
}

func (r *UpgradeExclusion) Validate() error {
	if r.Version != exclusionVersion {
		return fmt.Errorf("upgrade exclusion record version %d is not %d", r.Version, exclusionVersion)
	}
	if r.Scope != "user" && r.Scope != "machine" {
		return fmt.Errorf("upgrade exclusion scope %q is not user or machine", r.Scope)
	}
	if len(r.Folders) == 0 {
		return errors.New("upgrade exclusion record names no folder")
	}
	for _, folder := range r.Folders {
		if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || filepath.Dir(folder) == folder {
			return fmt.Errorf("upgrade exclusion folder %q is not a clean absolute non-root path", folder)
		}
	}
	// Created 0 is a holder that was unreadable when the record was written.
	if r.Installer.PID == 0 || r.Installer.Created < 0 {
		return errors.New("upgrade exclusion record names no installer process")
	}
	if r.Begun.IsZero() {
		return errors.New("upgrade exclusion record has no start time")
	}
	return nil
}

func (r *UpgradeExclusion) covers(image string) bool {
	return insideAnyFolder(fileid.CanonicalProgramPath(image), r.Folders)
}

// ExclusionEnv is the record's storage, trust and liveness. Tests substitute
// each part; systemExclusionEnv is the installed behaviour.
type ExclusionEnv struct {
	Lock         func(context.Context, string, string) (func(), error)
	Path         func(scope string) (string, error)
	Read         func(path string) ([]byte, error)
	Write        func(path, scope string, data []byte) error
	WriteContext func(context.Context, string, string, []byte) error
	Remove       func(path string) error
	Trusted      func(path, scope string) error
	Alive        func(holder ProcessIdentity, begun time.Time) bool
	ProveLive    func(holder ProcessIdentity) bool
	Ended        func(holder ProcessIdentity) bool
	Retire       func(context.Context, string, string) error
	Now          func() time.Time
}

func SystemExclusionEnv() ExclusionEnv {
	return ExclusionEnv{
		Lock:         LockUpgradeScope,
		Path:         ExclusionPath,
		Read:         ReadExclusionFile,
		Write:        WriteExclusionFile,
		WriteContext: WriteExclusionFileContext,
		Remove:       RemoveExclusionFile,
		Trusted:      TrustedExclusionFile,
		Alive:        func(holder ProcessIdentity, begun time.Time) bool { return ProcessAlive(holder, begun, time.Now()) },
		ProveLive:    func(holder ProcessIdentity) bool { return ProveUpgradeInstallerLive(holder, SystemUpgradeCensusOps()) },
		Ended:        UpgradeInstallerEnded,
		Retire:       RetireUpgradeAdmission,
		Now:          time.Now,
	}
}

func (e ExclusionEnv) LockScope(ctx context.Context, scope string) (string, func(), error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	path, err := e.Path(scope)
	if err != nil {
		return "", nil, err
	}
	unlock := func() {}
	if e.Lock != nil {
		unlock, err = e.Lock(ctx, path, scope)
		if err != nil {
			return "", nil, fmt.Errorf("upgrade exclusion stage=scope-lock scope=%s: %w", scope, err)
		}
	}
	return path, unlock, nil
}

func ExclusionPath(scope string) (string, error) {
	dir, err := upgradeDirectory(scope)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "exclusion.json"), nil
}

// Load returns nil when no record exists. An error means a record exists and
// cannot be trusted or read.
func (e ExclusionEnv) Load(scope string) (*UpgradeExclusion, string, error) {
	path, err := e.Path(scope)
	if err != nil {
		return nil, "", err
	}
	data, err := e.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, path, nil
	}
	if err != nil {
		return nil, path, fmt.Errorf("upgrade exclusion stage=read scope=%s path=%q: %w", scope, path, err)
	}
	if err := e.Trusted(path, scope); err != nil {
		return nil, path, fmt.Errorf("upgrade exclusion stage=verify-file-owner scope=%s path=%q: %w", scope, path, err)
	}
	record, err := DecodeExclusion(data)
	if err != nil {
		return nil, path, fmt.Errorf("upgrade exclusion stage=decode scope=%s path=%q: %w", scope, path, err)
	}
	if record.Scope != scope {
		return nil, path, fmt.Errorf("upgrade exclusion record %s is for scope %s", path, record.Scope)
	}
	return record, path, nil
}

func (e ExclusionEnv) store(scope string, record *UpgradeExclusion) error {
	return e.storeContext(context.Background(), scope, record)
}

func (e ExclusionEnv) storeContext(ctx context.Context, scope string, record *UpgradeExclusion) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := record.Validate(); err != nil {
		return err
	}
	path, err := e.Path(scope)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if e.WriteContext != nil {
		return e.WriteContext(ctx, path, scope, append(data, '\n'))
	}
	return e.Write(path, scope, append(data, '\n'))
}

// Active is the live record covering image, if any. Records that cannot be
// trusted or read are reported in notes and exclude nothing.
func (e ExclusionEnv) Active(image string) (*UpgradeExclusion, []string) {
	var notes []string
	for _, scope := range []string{"user", "machine"} {
		record, path, err := e.Load(scope)
		if err != nil {
			notes = append(notes, fmt.Sprintf("ignored upgrade exclusion %s: %v", path, err))
			continue
		}
		if record == nil || !record.covers(image) {
			continue
		}
		if !e.Alive(record.Installer, record.Begun) {
			notes = append(notes, fmt.Sprintf("ignored upgrade exclusion %s: installer process %d is gone", path, record.Installer.PID))
			continue
		}
		return record, notes
	}
	return nil, notes
}

func (e ExclusionEnv) Begin(scope string, folders []string, holder ProcessIdentity) error {
	return e.BeginContext(context.Background(), scope, folders, holder)
}

func (e ExclusionEnv) BeginContext(ctx context.Context, scope string, folders []string, holder ProcessIdentity, tokens ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	if token != "" && !validUpgradeChain(token) {
		return errors.New("invalid upgrade chain token")
	}
	path, unlock, err := e.LockScope(ctx, scope)
	if err != nil {
		return err
	}
	defer unlock()
	existing, _, err := e.Load(scope)
	if err == nil && existing != nil && existing.Installer != holder && e.Alive(existing.Installer, existing.Begun) {
		if !e.MatchingChain(path, scope, token, existing.Installer) {
			return fmt.Errorf("installer process %d already holds the %s upgrade exclusion for %s",
				existing.Installer.PID, scope, strings.Join(existing.Folders, "; "))
		}
		for _, folder := range folders {
			if !containsFolder(existing.Folders, folder) {
				existing.Folders = append(existing.Folders, folder)
			}
		}
		if err := e.storeContext(ctx, scope, existing); err != nil {
			return err
		}
		return e.StoreJoinedUpgrade(ctx, path, existing, holder)
	}
	if token != "" {
		if path == "" {
			var err error
			path, err = e.Path(scope)
			if err != nil {
				return err
			}
		}
		data, err := json.Marshal(UpgradeChain{Version: 1, Scope: scope, Token: token, Holder: holder})
		if err != nil {
			return err
		}
		if e.WriteContext != nil {
			err = e.WriteContext(ctx, ChainPath(path), scope, append(data, '\n'))
		} else {
			err = e.Write(ChainPath(path), scope, append(data, '\n'))
		}
		if err != nil {
			return err
		}
	}
	return e.storeContext(ctx, scope, &UpgradeExclusion{Version: exclusionVersion, Scope: scope, Folders: folders, Installer: holder, Begun: e.Now().UTC()})
}

// Release removes the record. Rollback releases before activating, so the
// activation is not refused by its own record.
func (e ExclusionEnv) Release(scope string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	notes, _ := e.RemoveContext(ctx, scope)
	return notes
}

func (e ExclusionEnv) RemoveContext(ctx context.Context, scope string) ([]string, error) {
	path, unlock, err := e.LockScope(ctx, scope)
	if err != nil {
		return []string{fmt.Sprintf("could not release %s upgrade exclusion: %v", scope, err)}, err
	}
	defer unlock()
	return e.removeLocked(path, scope)
}

func (e ExclusionEnv) removeLocked(path, scope string) ([]string, error) {
	var notes []string
	if err := e.Remove(path); errors.Is(err, fs.ErrNotExist) {
		notes = append(notes, fmt.Sprintf("no %s upgrade exclusion was held", scope))
	} else if err != nil {
		notes = append(notes, fmt.Sprintf("could not remove upgrade exclusion %s: %v", path, err))
		return notes, err // Keep the matching sidecar when the guard could not be removed.
	}
	if err := e.Remove(removalPath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A removal record left behind names an installer that is gone and
		// changes no answer.
		notes = append(notes, fmt.Sprintf("could not remove removal record: %v", err))
	}
	if err := e.Remove(ChainPath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		notes = append(notes, fmt.Sprintf("could not remove upgrade chain: %v", err))
		return notes, err
	}
	if err := e.Remove(JoinedUpgradePath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		notes = append(notes, fmt.Sprintf("could not remove joined upgrade admission: %v", err))
		return notes, err
	}
	return notes, nil
}

func (e ExclusionEnv) Refusal(image string) error {
	record, _ := e.Active(image)
	if record == nil {
		return nil
	}
	if e.removing(record) {
		return fmt.Errorf("%w; %w: %s is being removed by installer process %d since %s",
			ErrUpgradeInProgress, errRemovalInProgress, strings.Join(record.Folders, "; "), record.Installer.PID, record.Begun.Format(time.RFC3339))
	}
	return fmt.Errorf("%w: %s is being replaced by installer process %d since %s; activation resumes when that installation finishes",
		ErrUpgradeInProgress, strings.Join(record.Folders, "; "), record.Installer.PID, record.Begun.Format(time.RFC3339))
}

// RefuseDuringUpgrade is the activation gate for this program's own folder.
// The refusal carries exit status 1 (exitUpgradeInProgress).
func RefuseDuringUpgrade() error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot check the upgrade exclusion without this program's path: %w", err)
	}
	return UpgradeRefusal(SystemExclusionEnv().Refusal(self))
}

func UpgradeRefusal(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUpgradeInProgress) {
		return &ExitError{Code: ExitUpgradeInProgress, Err: err}
	}
	return err
}

func OpenExclusionRead(path string) (fileid.Handle, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileid.Handle{}, err
	}
	if !info.Mode().IsRegular() {
		return fileid.Handle{}, fmt.Errorf("upgrade exclusion %s is not a regular file", path)
	}
	// The existing file-identity reader shares delete on Windows. A retained
	// old reader therefore keeps its old bytes while atomic replacement gives
	// new readers the new record. Links remain refused and ownership is still
	// checked by exclusionEnv.load before a record can exclude activation.
	return fileid.Open(context.Background(), fileid.Self, path, fileid.Options{Read: true, Links: fileid.RefuseLinks})
}

func ReadExclusionFile(path string) ([]byte, error) {
	held, err := OpenExclusionRead(path)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	return io.ReadAll(io.LimitReader(held.File(), ExclusionMaxBytes+1))
}

func WriteExclusionFile(path, scope string, data []byte) error {
	return WriteExclusionFileContext(context.Background(), path, scope, data)
}

func WriteExclusionFileContext(ctx context.Context, path, scope string, data []byte) (failure error) {
	stage := "secure-directories"
	defer func() {
		if failure != nil {
			failure = fmt.Errorf("upgrade exclusion stage=%s scope=%s path=%q: %w", stage, scope, path, failure)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if scope == "machine" {
		if err := secureMachineDirectories(dir); err != nil {
			return err
		}
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	stage = "open-storage-root"
	held, err := fileid.Open(context.Background(), fileid.Self, dir, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer held.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	stage = "create-temporary"
	tmp, err := os.CreateTemp(dir, "exclusion-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	stage = "write-temporary"
	_, err = tmp.Write(data)
	if err == nil {
		stage = "sync-temporary"
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		stage = "close-temporary"
		err = closeErr
	}
	if err == nil {
		stage = "replace-record"
		// Root.Rename uses Windows' native replace/POSIX rename, also used by
		// the CAS owner. Legacy MoveFileEx refuses a live destination reader.
		// The temporary bytes were synced above; both names stay in this root.
		var root *os.Root
		root, err = os.OpenRoot(dir)
		if err == nil {
			var descriptor *os.File
			descriptor, err = root.Open(".")
			if err == nil {
				actual, identityErr := fileid.FromFile(context.Background(), descriptor)
				err = identityErr
				if err == nil {
					if !actual.FileID().Equal(held.FileID()) {
						err = errors.New("exclusion replacement root changed after no-link admission")
					}
					err = errors.Join(err, actual.Close())
				}
				err = errors.Join(err, descriptor.Close())
			}
		}
		if err == nil {
			err = replaceExclusionContext(ctx, root, held.FileID(), path, name, scope, data)
		}
		if root != nil {
			if closeErr := root.Close(); err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		if removeErr := RemoveExclusionFile(name); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove temporary exclusion %s: %w", name, removeErr))
		}
	}
	return err
}

// Native deletion keeps read-only attributes intact. os.Remove on Windows
// retries after clearing FILE_ATTRIBUTE_READONLY, which is inappropriate for
// an exclusion whose removal failed. Sharing failures leave the guard held.
func RemoveExclusionFile(path string) (failure error) {
	held, err := OpenExclusionRead(path)
	if err != nil {
		return fmt.Errorf("upgrade exclusion stage=remove-admission path=%q: %w", path, err)
	}
	defer func() {
		if err := held.Close(); err != nil {
			failure = errors.Join(failure, fmt.Errorf("upgrade exclusion stage=close-removal-handle path=%q: %w", path, err))
		}
	}()
	name, err := windows.UTF16PtrFromString(fileid.CanonicalProgramPath(path))
	if err != nil {
		return err
	}
	if err := windows.DeleteFile(name); err != nil {
		return fmt.Errorf("upgrade exclusion stage=remove-record path=%q: %w", path, err)
	}
	return nil
}

// TrustedExclusionFile accepts a machine record only from SYSTEM or
// Administrators, and a user record from those or the current user. A record a
// standard user wrote cannot block another account's activation.
func TrustedExclusionFile(path, scope string) error {
	owner, err := PathOwner(path)
	if err != nil {
		return err
	}
	return TrustedExclusionOwner(owner, scope)
}

func TrustedExclusionOwner(owner *windows.SID, scope string) error {
	if owner == nil {
		return errors.New("upgrade exclusion has no native owner")
	}
	if AdministrativeSID(owner) {
		return nil
	}
	if scope == "user" {
		sid, err := CurrentUserSID()
		if err == nil {
			current, parseErr := windows.StringToSid(sid)
			if parseErr == nil && windows.EqualSid(owner, current) {
				return nil
			}
		}
	}
	return fmt.Errorf("owned by %s, which cannot hold the %s upgrade exclusion", owner, scope)
}

// ProcessAlive reports whether holder still names the same running process. A
// holder recorded with creation time 0 is never compared: it is honoured while
// its PID exists and the record is younger than exclusionUnverifiedLimit.
func ProcessAlive(holder ProcessIdentity, begun, now time.Time) bool {
	withinLimit := now.Sub(begun) < ExclusionUnverifiedLimit
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, holder.PID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return false
	}
	if err != nil {
		return withinLimit
	}
	defer windows.CloseHandle(h)
	if holder.Created == 0 {
		state, err := windows.WaitForSingleObject(h, 0)
		return withinLimit && err == nil && state == uint32(windows.WAIT_TIMEOUT)
	}
	created, err := HandleCreated(h)
	if err != nil {
		return withinLimit
	}
	if created != holder.Created {
		return false
	}
	state, err := windows.WaitForSingleObject(h, 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}

// IdentityOps are the process queries installerIdentity makes. Tests substitute
// them; systemIdentityOps is the installed behaviour.
type IdentityOps struct {
	Self func() uint32
	// parent returns the parent PID and image name from the process snapshot.
	Parent func(pid uint32) (uint32, string, error)
	// created is this process's creation time.
	Created func() (int64, error)
	// inspect opens pid and returns its creation time and full image path. An
	// OpenProcess failure is returned as *openProcessError.
	Inspect func(pid uint32) (int64, string, error)
	// installerService reports whether pid, created at created, is the
	// running Windows Installer service process at the system msiexec.exe.
	InstallerService func(pid uint32, created int64) bool
	// note records a line in the installer actions log.
	Note func(string)
}

// InstallerClockStep bounds how much younger than this action the Windows
// Installer service may appear after the wall clock stepped back.
const InstallerClockStep = 120 * time.Second

type OpenProcessError struct {
	Pid uint32
	Err error
}

func (e *OpenProcessError) Error() string {
	return fmt.Sprintf("open parent process %d: %v", e.Pid, e.Err)
}

func (e *OpenProcessError) Unwrap() error { return e.Err }

func SystemIdentityOps() IdentityOps {
	return IdentityOps{
		Self:             func() uint32 { return uint32(os.Getpid()) },
		Parent:           parentProcess,
		Created:          func() (int64, error) { return HandleCreated(windows.CurrentProcess()) },
		Inspect:          InspectProcess,
		InstallerService: WindowsInstallerService,
		Note: func(line string) {
			RecordInstallerNote(InstallerActionsPath, "machine", "installer identity", line, time.Now())
		},
	}
}

// WindowsInstallerService reports whether pid runs the msiserver service from
// the system msiexec.exe. It holds a handle to pid while it compares the
// creation time, reads the image and asks the service manager for the service
// process, so the PID cannot name another process between those reads.
func WindowsInstallerService(pid uint32, created int64) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	if at, err := HandleCreated(h); err != nil || at != created {
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return false
	}
	system, err := windows.GetSystemDirectory()
	if err != nil || !identity.SamePathName(filepath.Clean(windows.UTF16ToString(buf[:size])), filepath.Join(system, "msiexec.exe")) {
		return false
	}
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(manager)
	name, _ := windows.UTF16PtrFromString("msiserver")
	service, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(service)
	status, err := UpgradeServiceProcess(service)
	return err == nil && status.CurrentState == windows.SERVICE_RUNNING && status.ProcessId == pid
}

func InstallerIdentity() (ProcessIdentity, error) {
	return InstallerIdentityWith(SystemIdentityOps())
}

// InstallerIdentityWith is this custom action's parent: the Windows Installer
// process running the transaction script. A parent created after this process
// means its PID was reused, and is refused, unless the parent is the running
// Windows Installer service process at the system msiexec.exe and is younger by
// at most installerClockStep: creation times follow the wall clock, which a time
// sync can step back between the service start and this action's start. A parent this account may not open
// is named by its snapshot PID and image with creation time 0.
func InstallerIdentityWith(ops IdentityOps) (ProcessIdentity, error) {
	parent, name, err := ops.Parent(ops.Self())
	if err != nil {
		return ProcessIdentity{}, err
	}
	own, err := ops.Created()
	if err != nil {
		return ProcessIdentity{}, err
	}
	created, image, err := ops.Inspect(parent)
	var denied *OpenProcessError
	if errors.As(err, &denied) && errors.Is(denied.Err, windows.ERROR_ACCESS_DENIED) {
		return ProcessIdentity{PID: parent, Created: 0, Image: name}, nil
	}
	if err != nil {
		return ProcessIdentity{}, err
	}
	if created <= 0 {
		return ProcessIdentity{}, fmt.Errorf("parent process %d reported no creation time", parent)
	}
	if created > own {
		step := time.Duration(created - own)
		if step > InstallerClockStep || ops.InstallerService == nil || !ops.InstallerService(parent, created) {
			return ProcessIdentity{}, fmt.Errorf("parent process %d was created after this process; its PID was reused", parent)
		}
		if ops.Note != nil {
			ops.Note(fmt.Sprintf("installer parent %d is %s younger than this process; accepted as a clock step back", parent, step))
		}
	}
	return ProcessIdentity{PID: parent, Created: created, Image: image}, nil
}

func InspectProcess(pid uint32) (int64, string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, "", &OpenProcessError{Pid: pid, Err: err}
	}
	defer windows.CloseHandle(h)
	created, err := HandleCreated(h)
	if err != nil {
		return 0, "", err
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return 0, "", err
	}
	return created, windows.UTF16ToString(buf[:size]), nil
}

func parentProcess(pid uint32) (uint32, string, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "", err
	}
	defer windows.CloseHandle(snap)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		if entry.ProcessID == pid {
			if entry.ParentProcessID == 0 {
				return 0, "", fmt.Errorf("process %d has no parent", pid)
			}
			parent := entry.ParentProcessID
			for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
				if entry.ProcessID == parent {
					return parent, windows.UTF16ToString(entry.ExeFile[:]), nil
				}
			}
			return 0, "", fmt.Errorf("parent process %d of %d is not in the process snapshot", parent, pid)
		}
	}
	return 0, "", fmt.Errorf("process %d is not in the process snapshot", pid)
}

func HandleCreated(h windows.Handle) (int64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return created.Nanoseconds(), nil
}

func CurrentUserSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

func insideAnyFolder(image string, folders []string) bool {
	for _, folder := range folders {
		if InsideFolder(image, folder) {
			return true
		}
	}
	return false
}

// InsideFolder reports whether a running image lies in a covered folder
// (identity.InsideRel: by file identity when the folder exists). A path
// identity refuses or cannot read counts as inside: an image that cannot
// be placed blocks the upgrade (fails closed).
func InsideFolder(image, folder string) bool {
	_, inside, err := identity.InsideRel(image, folder)
	return inside || err != nil
}
