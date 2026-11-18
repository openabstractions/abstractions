package oasetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	rights "github.com/openabstractions/abstraction-rights/go/names"
	"golang.org/x/sys/windows"
)

const (
	ProviderPredecessorLimit = 8 << 10
	FeatureInstalled         = "installed"
	FeatureAbsent            = "absent"
)

var productVersionPattern = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}(\.[0-9]{1,5})?$`)

var ErrProviderInstallPredecessor = errors.New("rights: installed predecessor evidence is unavailable")

type ProviderInstallProduct struct {
	Code    string `json:"code"`
	Version string `json:"version"`
	Root    string `json:"root"`
}

type InstalledRuntimeFile struct {
	Key     string `json:"key"`
	Created int64  `json:"created"`
}

// ProviderInstallPredecessor is the upgrade receipt. Its JSON holds the
// head's keys, then one key per receipt feature of the component table in
// that table's order, then "runtime".
type ProviderInstallPredecessor struct {
	ProviderInstallHead
	// Features holds "installed" or "absent" per receipt feature's provider.
	Features map[string]string
	Runtime  InstalledRuntimeFile
}

type ProviderInstallHead struct {
	Schema    int                    `json:"schema"`
	Scope     string                 `json:"scope"`
	Installer ProcessIdentity        `json:"installer"`
	Begun     time.Time              `json:"begun"`
	Old       ProviderInstallProduct `json:"old"`
	Incoming  ProviderInstallProduct `json:"incoming"`
}

// receiptFeature is one optional MSI feature: its name, its key in the
// upgrade receipt, the provider whose declaration it installed and that
// provider's program file.
type receiptFeature struct {
	Feature, Key, Provider, Program string
}

func (p ProviderInstallPredecessor) MarshalJSON() ([]byte, error) {
	head, err := json.Marshal(p.ProviderInstallHead)
	if err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(head, []byte("}"))
	for _, f := range ReceiptFeatures {
		key, _ := json.Marshal(f.Key)
		value, err := json.Marshal(p.Features[f.Provider])
		if err != nil {
			return nil, err
		}
		out = append(append(append(append(out, ','), key...), ':'), value...)
	}
	runtimeFile, err := json.Marshal(p.Runtime)
	if err != nil {
		return nil, err
	}
	out = append(append(out, `,"runtime":`...), runtimeFile...)
	return append(out, '}'), nil
}

func (p *ProviderInstallPredecessor) UnmarshalJSON(data []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &p.ProviderInstallHead); err != nil {
		return err
	}
	if raw, ok := keys["runtime"]; ok {
		if err := json.Unmarshal(raw, &p.Runtime); err != nil {
			return err
		}
	}
	p.Features = map[string]string{}
	for _, f := range ReceiptFeatures {
		var value string
		if raw, ok := keys[f.Key]; ok {
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
		}
		p.Features[f.Provider] = value
	}
	return nil
}

func (p ProviderInstallPredecessor) featureInstalled(provider string) bool {
	return p.Features[provider] == FeatureInstalled
}

// InstalledRoster says, per receipt feature's provider, whether the old
// installation installed it.
func (p ProviderInstallPredecessor) InstalledRoster() map[string]bool {
	out := make(map[string]bool, len(ReceiptFeatures))
	for _, f := range ReceiptFeatures {
		out[f.Provider] = p.featureInstalled(f.Provider)
	}
	return out
}

func (p ProviderInstallPredecessor) featuresValid() bool {
	for _, f := range ReceiptFeatures {
		if v := p.Features[f.Provider]; v != FeatureInstalled && v != FeatureAbsent {
			return false
		}
	}
	return len(p.Features) == len(ReceiptFeatures)
}

func (p ProviderInstallProduct) Valid() bool {
	return ProductCodePattern.MatchString(p.Code) && p.Code == strings.ToUpper(p.Code) &&
		productVersionPattern.MatchString(p.Version) && len(p.Root) <= 1024 && filepath.IsAbs(p.Root) &&
		!strings.HasPrefix(p.Root, `\\`) &&
		filepath.Clean(p.Root) == p.Root && filepath.Dir(p.Root) != p.Root && !strings.ContainsRune(p.Root, '"')
}

func (p ProviderInstallProduct) Same(other ProviderInstallProduct) bool {
	return p.Code == other.Code && p.Version == other.Version && identity.SamePathName(p.Root, other.Root)
}

func (f InstalledRuntimeFile) Valid() bool {
	return len(f.Key) > 0 && len(f.Key) <= 128 && f.Created > 0
}

func (p ProviderInstallPredecessor) valid() bool {
	return p.Schema == 1 && (p.Scope == "machine" || p.Scope == "user") && p.Installer.PID != 0 &&
		p.Installer.Created >= 0 && !p.Begun.IsZero() && p.Old.Valid() && p.Incoming.Valid() &&
		p.Old.Code != p.Incoming.Code && p.Old.Version != p.Incoming.Version &&
		(p.Old.Version == "0.8.0" || p.Old.Version == "0.8.1") &&
		p.featuresValid() &&
		(p.Runtime == (InstalledRuntimeFile{}) || p.Runtime.Valid())
}

func (p ProviderInstallPredecessor) MayCommit(scope, code string, installer ProcessIdentity, begun time.Time) bool {
	return p.Scope == scope && p.Incoming.Code == code && p.Installer == installer && p.Begun.Equal(begun) &&
		p.Runtime == (InstalledRuntimeFile{})
}

func ProviderPredecessorPath(exclusion, incoming string) string {
	return filepath.Join(filepath.Dir(exclusion), "provider-predecessor-"+incoming+".json")
}

func ProviderInstallScope(scope string) uintptr {
	if scope == "machine" {
		return msiContextMachine
	}
	return msiContextUserUnmanaged
}

func ReadProviderInstallProduct(info ProductInfoFunc, code string) (ProviderInstallProduct, error) {
	version, err := info(code, "VersionString")
	if err != nil {
		return ProviderInstallProduct{}, err
	}
	folder, err := info(code, "InstallLocation")
	if err != nil {
		return ProviderInstallProduct{}, err
	}
	root, err := UserInstallFolder(folder)
	if err != nil {
		return ProviderInstallProduct{}, ErrProviderInstallPredecessor
	}
	product := ProviderInstallProduct{strings.ToUpper(code), version, fileid.StripExtendedPathPrefix(root)}
	if !product.Valid() {
		return ProviderInstallProduct{}, ErrProviderInstallPredecessor
	}
	return product, nil
}

var procMsiQueryFeatureStateEx = windows.NewLazySystemDLL("msi.dll").NewProc("MsiQueryFeatureStateExW")

func installedProviderFeature(scope string, code, feature string) (string, error) {
	if err := procMsiQueryFeatureStateEx.Find(); err != nil {
		return "", err
	}
	c, err := windows.UTF16PtrFromString(code)
	if err != nil {
		return "", err
	}
	f, err := windows.UTF16PtrFromString(feature)
	if err != nil {
		return "", err
	}
	var state int32
	result, _, callErr := procMsiQueryFeatureStateEx.Call(uintptr(unsafe.Pointer(c)), 0, ProviderInstallScope(scope),
		uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(&state)))
	return ProviderFeatureState(result, state, callErr)
}

func ProviderFeatureState(result uintptr, state int32, callErr error) (string, error) {
	const errorUnknownFeature = syscall.Errno(1606)
	const installStateAbsent, installStateLocal = 2, 3
	// A registered product can omit the feature from its package. Unknown
	// product, context, advertised or damaged state supplies no fact.
	if result == uintptr(errorUnknownFeature) || result == 0 && state == installStateAbsent {
		return FeatureAbsent, nil
	}
	if result != 0 {
		return "", msiError(result, callErr)
	}
	if state == installStateLocal {
		return FeatureInstalled, nil
	}
	return "", ErrProviderInstallPredecessor
}

func providerPredecessorInfo(scope string) ProductInfoFunc {
	return func(code, property string) (string, error) {
		return MsiProductInfoIn(ProviderInstallScope(scope), code, property)
	}
}

// Stage after the existing exclusion owner stops the predecessor, before MSI
// replaces it. Only the same transaction's commit can bind this stage to an
// installed runtime file. This record never writes an account permission.
func stageProviderInstallPredecessor(request ServiceRequest, predecessors []RelatedProduct, holder ProcessIdentity, env ExclusionEnv) error {
	if request.Incoming == "" || len(predecessors) != 1 {
		return nil
	}
	prior := predecessors[0]
	if prior.Version != "0.8.0" && prior.Version != "0.8.1" {
		return nil
	}
	return withProviderInstallExclusion(request.Scope, holder, env, func(path string, guard *UpgradeExclusion, admitted ProcessIdentity) error {
		codes, err := InstalledCoreProducts()
		if err != nil || len(codes) > 8 || !slices.ContainsFunc(codes, func(code string) bool { return strings.EqualFold(code, prior.Code) }) {
			return ErrProviderInstallPredecessor
		}
		old, err := ReadProviderInstallProduct(providerPredecessorInfo(request.Scope), prior.Code)
		if err != nil || old.Version != prior.Version || !containsFolder(guard.Folders, old.Root) {
			return ErrProviderInstallPredecessor
		}
		root, err := UserInstallFolder(request.Folder)
		if err != nil || !containsFolder(guard.Folders, root) {
			return ErrProviderInstallPredecessor
		}
		features := map[string]string{}
		for _, f := range ReceiptFeatures {
			state, err := installedProviderFeature(request.Scope, old.Code, f.Feature)
			if err != nil {
				return ErrProviderInstallPredecessor
			}
			features[f.Provider] = state
		}
		p := ProviderInstallPredecessor{ProviderInstallHead: ProviderInstallHead{Schema: 1, Scope: request.Scope, Installer: admitted, Begun: guard.Begun, Old: old,
			Incoming: ProviderInstallProduct{request.Incoming, request.Version, fileid.StripExtendedPathPrefix(root)}}, Features: features}
		if err := p.CheckOldDeclarationRoster(); err != nil {
			return err
		}
		return WriteProviderPredecessor(env, ProviderPredecessorPath(path, "pending"), p)
	})
}

func (p ProviderInstallPredecessor) CheckOldDeclarationRoster() error {
	path := filepath.Join(p.Old.Root, "tools", InstallationDeclarationsDir)
	want := map[string]bool{}
	anyInstalled := false
	for provider, installed := range p.InstalledRoster() {
		want[provider+".json"] = installed
		anyInstalled = anyInstalled || installed
	}
	// An omitted MSI feature does not explain an unexpected loose declaration
	// left where this predecessor read its installed providers.
	folder, err := fileid.Open(context.Background(), fileid.Self, path, fileid.Options{Read: true, Links: fileid.RefuseLinks})
	if errors.Is(err, os.ErrNotExist) && !anyInstalled {
		return nil
	}
	if err != nil {
		return ErrProviderInstallPredecessor
	}
	defer folder.Close()
	entries, err := folder.File().ReadDir(len(want) + 1)
	if !errors.Is(err, io.EOF) && err != nil || len(entries) > len(want) {
		return ErrProviderInstallPredecessor
	}
	for _, entry := range entries {
		found := ""
		for name, installed := range want {
			if installed && identity.SamePathName(entry.Name(), name) {
				found = name
			}
		}
		if found == "" || !entry.Type().IsRegular() {
			return ErrProviderInstallPredecessor
		}
		delete(want, found)
	}
	for _, installed := range want {
		if installed {
			return ErrProviderInstallPredecessor
		}
	}
	return nil
}

func withProviderInstallExclusion(scope string, holder ProcessIdentity, env ExclusionEnv, use func(string, *UpgradeExclusion, ProcessIdentity) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), rights.DecisionReadBudget)
	defer cancel()
	path, unlock, err := env.LockScope(ctx, scope)
	if err != nil {
		return providerPredecessorStage("scope lock", err)
	}
	defer unlock()
	guard, _, err := env.Load(scope)
	if err != nil || guard == nil {
		return providerPredecessorStage("exclusion", errors.Join(err, errors.New("no exclusion record")))
	}
	admitted, err := env.AdmittedUpgradeInstaller(path, guard)
	if err != nil {
		return providerPredecessorStage("admitted installer", err)
	}
	if !SameUpgradeInstaller(admitted, holder) {
		return providerPredecessorStage("admitted installer", fmt.Errorf("admitted %+v, caller %+v", admitted, holder))
	}
	return use(path, guard, admitted)
}

// providerPredecessorStage keeps the sentinel for callers and names the
// failed check and its cause for the installer actions log.
func providerPredecessorStage(stage string, cause error) error {
	if errors.Is(cause, ErrProviderInstallPredecessor) {
		return fmt.Errorf("%s: %w", stage, cause)
	}
	return fmt.Errorf("%w: %s: %w", ErrProviderInstallPredecessor, stage, cause)
}

func WriteProviderPredecessor(env ExclusionEnv, path string, p ProviderInstallPredecessor) error {
	data, err := json.Marshal(p)
	if err != nil || !p.valid() || len(data) > ProviderPredecessorLimit {
		return ErrProviderInstallPredecessor
	}
	return env.Write(path, p.Scope, data)
}

func DecodeProviderPredecessor(data []byte) (ProviderInstallPredecessor, error) {
	var p ProviderInstallPredecessor
	if len(data) > ProviderPredecessorLimit || json.Unmarshal(data, &p) != nil || !p.valid() {
		return ProviderInstallPredecessor{}, ErrProviderInstallPredecessor
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(canonical, data) {
		return ProviderInstallPredecessor{}, ErrProviderInstallPredecessor
	}
	return p, nil
}

func commitProviderInstallPredecessor(scope, incoming string) error {
	holder, err := InstallerIdentity()
	if err != nil {
		return err
	}
	env := SystemExclusionEnv()
	return withProviderInstallExclusion(scope, holder, env, func(path string, guard *UpgradeExclusion, admitted ProcessIdentity) error {
		data, err := ReadProviderPredecessorFile(scope, "pending")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return providerPredecessorStage("read pending", err)
		}
		p, err := DecodeProviderPredecessor(data)
		if err != nil {
			return providerPredecessorStage("decode pending", err)
		}
		if !p.MayCommit(scope, incoming, admitted, guard.Begun) {
			return providerPredecessorStage("pending installer", fmt.Errorf("staged by %+v at %s, committed by %+v at %s",
				p.Installer, p.Begun.Format(time.RFC3339Nano), admitted, guard.Begun.Format(time.RFC3339Nano)))
		}
		registered, err := ReadProviderInstallProduct(providerPredecessorInfo(scope), incoming)
		if err != nil {
			return providerPredecessorStage("incoming registration", err)
		}
		if !p.Incoming.Same(registered) {
			return providerPredecessorStage("incoming registration", fmt.Errorf("staged %+v, registered %+v", p.Incoming, registered))
		}
		p.Runtime, err = ProviderPredecessorRuntimeFile(context.Background(), scope, registered.Root)
		if err != nil {
			return providerPredecessorStage("runtime file", err)
		}
		if err := WriteProviderPredecessor(env, ProviderPredecessorPath(path, incoming), p); err != nil {
			return err
		}
		return env.Remove(ProviderPredecessorPath(path, "pending"))
	})
}

// isProviderPredecessorRecord names the records this scope's upgrades write
// beside the exclusion: the pending stage and each committed product's.
func isProviderPredecessorRecord(name string) bool {
	code, ok := strings.CutPrefix(name, "provider-predecessor-")
	if !ok {
		return false
	}
	code, ok = strings.CutSuffix(code, ".json")
	return ok && (code == "pending" || ProductCodePattern.MatchString(code))
}

func providerPredecessorRecords(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []string
	for _, entry := range entries {
		if isProviderPredecessorRecord(entry.Name()) && entry.Type().IsRegular() {
			records = append(records, filepath.Join(dir, entry.Name()))
		}
	}
	return records, nil
}

// A real removal ends every provider predecessor record of its scope while it
// holds the scope's exclusion. The removed product's runtime was their only
// reader, and a stage whose commit never ran has no successor. The removal's
// release then prunes the emptied upgrade folder. A scope without records is
// left untouched, its lock included. A record that stays is named; it fails
// nothing.
func RetireProviderInstallPredecessors(scope string, holder ProcessIdentity, env ExclusionEnv) error {
	exclusion, err := env.Path(scope)
	if err != nil {
		return err
	}
	if records, err := providerPredecessorRecords(filepath.Dir(exclusion)); err != nil || len(records) == 0 {
		return err
	}
	return withProviderInstallExclusion(scope, holder, env, func(path string, _ *UpgradeExclusion, _ ProcessIdentity) error {
		records, failure := providerPredecessorRecords(filepath.Dir(path))
		for _, record := range records {
			if err := env.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
				failure = errors.Join(failure, fmt.Errorf("%s: %w", record, err))
			}
		}
		return failure
	})
}

func ProviderPredecessorRuntimeFile(ctx context.Context, scope, root string) (InstalledRuntimeFile, error) {
	path := filepath.Join(root, "tools", "openabstractions.exe")
	held, err := OpenHeldApplicationImage(ctx, fileid.Self, path)
	if err != nil {
		return InstalledRuntimeFile{}, err
	}
	defer held.Close()
	owners := trustedpath.MachineOwners()
	owners.Account = scope == "user"
	if err := trustedpath.CheckHandle(windows.Handle(held.File.Fd()), false, owners); err != nil {
		return InstalledRuntimeFile{}, err
	}
	if err := trustedpath.CheckExecutable(path, owners); err != nil {
		return InstalledRuntimeFile{}, err
	}
	return InstalledRuntimeFile{held.Key, held.Stamp.CreationTime.Nanoseconds()}, held.Recheck(ctx)
}

func ReadProviderPredecessorFile(scope, code string) ([]byte, error) {
	exclusion, err := ExclusionPath(scope)
	if err != nil {
		return nil, err
	}
	path := ProviderPredecessorPath(exclusion, code)
	held, err := OpenExclusionRead(path)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	owners := trustedpath.MachineOwners()
	owners.Account = scope == "user"
	if err := trustedpath.CheckHandle(windows.Handle(held.File().Fd()), false, owners); err != nil {
		return nil, err
	}
	if err := CheckProviderPredecessorPath(path, filepath.Dir(exclusion), scope, owners); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(held.File(), ProviderPredecessorLimit+1))
}

func CheckProviderPredecessorPath(path, root, scope string, owners trustedpath.Owners) error {
	if scope == "machine" {
		return trustedpath.CheckFile(path, owners)
	}
	return trustedpath.CheckFileWithin(path, root, owners)
}
