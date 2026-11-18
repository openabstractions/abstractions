package main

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
	rights "github.com/openabstractions/abstraction-rights/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"golang.org/x/sys/windows"
)

const (
	providerPredecessorLimit = 8 << 10
	featureInstalled         = "installed"
	featureAbsent            = "absent"
)

var productVersionPattern = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}(\.[0-9]{1,5})?$`)
var errProviderInstallPredecessor = errors.New("rights: installed predecessor evidence is unavailable")

type providerInstallProduct struct {
	Code    string `json:"code"`
	Version string `json:"version"`
	Root    string `json:"root"`
}

type installedRuntimeFile struct {
	Key     string `json:"key"`
	Created int64  `json:"created"`
}

// providerInstallPredecessor is the upgrade receipt. Its JSON holds the
// head's keys, then one key per receipt feature of the component table in
// that table's order, then "runtime".
type providerInstallPredecessor struct {
	providerInstallHead
	// Features holds "installed" or "absent" per receipt feature's provider.
	Features map[string]string
	Runtime  installedRuntimeFile
}

type providerInstallHead struct {
	Schema    int                    `json:"schema"`
	Scope     string                 `json:"scope"`
	Installer processIdentity        `json:"installer"`
	Begun     time.Time              `json:"begun"`
	Old       providerInstallProduct `json:"old"`
	Incoming  providerInstallProduct `json:"incoming"`
}

var receiptFeatures = product.ReceiptFeatures()

func (p providerInstallPredecessor) MarshalJSON() ([]byte, error) {
	head, err := json.Marshal(p.providerInstallHead)
	if err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(head, []byte("}"))
	for _, f := range receiptFeatures {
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

func (p *providerInstallPredecessor) UnmarshalJSON(data []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &p.providerInstallHead); err != nil {
		return err
	}
	if raw, ok := keys["runtime"]; ok {
		if err := json.Unmarshal(raw, &p.Runtime); err != nil {
			return err
		}
	}
	p.Features = map[string]string{}
	for _, f := range receiptFeatures {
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

func (p providerInstallPredecessor) featureInstalled(provider string) bool {
	return p.Features[provider] == featureInstalled
}

// installedRoster says, per receipt feature's provider, whether the old
// installation installed it.
func (p providerInstallPredecessor) installedRoster() map[string]bool {
	out := make(map[string]bool, len(receiptFeatures))
	for _, f := range receiptFeatures {
		out[f.Provider] = p.featureInstalled(f.Provider)
	}
	return out
}

func (p providerInstallPredecessor) featuresValid() bool {
	for _, f := range receiptFeatures {
		if v := p.Features[f.Provider]; v != featureInstalled && v != featureAbsent {
			return false
		}
	}
	return len(p.Features) == len(receiptFeatures)
}

func (p providerInstallProduct) valid() bool {
	return productCodePattern.MatchString(p.Code) && p.Code == strings.ToUpper(p.Code) &&
		productVersionPattern.MatchString(p.Version) && len(p.Root) <= 1024 && filepath.IsAbs(p.Root) &&
		!strings.HasPrefix(p.Root, `\\`) &&
		filepath.Clean(p.Root) == p.Root && filepath.Dir(p.Root) != p.Root && !strings.ContainsRune(p.Root, '"')
}

func (p providerInstallProduct) same(other providerInstallProduct) bool {
	return p.Code == other.Code && p.Version == other.Version && identity.SamePathName(p.Root, other.Root)
}

func (f installedRuntimeFile) valid() bool {
	return len(f.Key) > 0 && len(f.Key) <= 128 && f.Created > 0
}

func (p providerInstallPredecessor) valid() bool {
	return p.Schema == 1 && (p.Scope == "machine" || p.Scope == "user") && p.Installer.PID != 0 &&
		p.Installer.Created >= 0 && !p.Begun.IsZero() && p.Old.valid() && p.Incoming.valid() &&
		p.Old.Code != p.Incoming.Code && p.Old.Version != p.Incoming.Version &&
		(p.Old.Version == "0.8.0" || p.Old.Version == "0.8.1") &&
		p.featuresValid() &&
		(p.Runtime == (installedRuntimeFile{}) || p.Runtime.valid())
}

func (p providerInstallPredecessor) mayCommit(scope, code string, installer processIdentity, begun time.Time) bool {
	return p.Scope == scope && p.Incoming.Code == code && p.Installer == installer && p.Begun.Equal(begun) &&
		p.Runtime == (installedRuntimeFile{})
}

func providerPredecessorPath(exclusion, incoming string) string {
	return filepath.Join(filepath.Dir(exclusion), "provider-predecessor-"+incoming+".json")
}

func providerInstallScope(scope string) uintptr {
	if scope == "machine" {
		return msiContextMachine
	}
	return msiContextUserUnmanaged
}

func readProviderInstallProduct(info productInfoFunc, code string) (providerInstallProduct, error) {
	version, err := info(code, "VersionString")
	if err != nil {
		return providerInstallProduct{}, err
	}
	folder, err := info(code, "InstallLocation")
	if err != nil {
		return providerInstallProduct{}, err
	}
	root, err := userInstallFolder(folder)
	if err != nil {
		return providerInstallProduct{}, errProviderInstallPredecessor
	}
	product := providerInstallProduct{strings.ToUpper(code), version, fileid.StripExtendedPathPrefix(root)}
	if !product.valid() {
		return providerInstallProduct{}, errProviderInstallPredecessor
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
	result, _, callErr := procMsiQueryFeatureStateEx.Call(uintptr(unsafe.Pointer(c)), 0, providerInstallScope(scope),
		uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(&state)))
	return providerFeatureState(result, state, callErr)
}

func providerFeatureState(result uintptr, state int32, callErr error) (string, error) {
	const errorUnknownFeature = syscall.Errno(1606)
	const installStateAbsent, installStateLocal = 2, 3
	// A registered product can omit the feature from its package. Unknown
	// product, context, advertised or damaged state supplies no fact.
	if result == uintptr(errorUnknownFeature) || result == 0 && state == installStateAbsent {
		return featureAbsent, nil
	}
	if result != 0 {
		return "", msiError(result, callErr)
	}
	if state == installStateLocal {
		return featureInstalled, nil
	}
	return "", errProviderInstallPredecessor
}

func providerPredecessorInfo(scope string) productInfoFunc {
	return func(code, property string) (string, error) {
		return msiProductInfoIn(providerInstallScope(scope), code, property)
	}
}

// Stage after the existing exclusion owner stops the predecessor, before MSI
// replaces it. Only the same transaction's commit can bind this stage to an
// installed runtime file. This record never writes an account permission.
func stageProviderInstallPredecessor(request serviceRequest, predecessors []relatedProduct, holder processIdentity, env exclusionEnv) error {
	if request.incoming == "" || len(predecessors) != 1 {
		return nil
	}
	prior := predecessors[0]
	if prior.version != "0.8.0" && prior.version != "0.8.1" {
		return nil
	}
	return withProviderInstallExclusion(request.scope, holder, env, func(path string, guard *upgradeExclusion, admitted processIdentity) error {
		codes, err := installedCoreProducts()
		if err != nil || len(codes) > 8 || !slices.ContainsFunc(codes, func(code string) bool { return strings.EqualFold(code, prior.code) }) {
			return errProviderInstallPredecessor
		}
		old, err := readProviderInstallProduct(providerPredecessorInfo(request.scope), prior.code)
		if err != nil || old.Version != prior.version || !containsFolder(guard.Folders, old.Root) {
			return errProviderInstallPredecessor
		}
		root, err := userInstallFolder(request.folder)
		if err != nil || !containsFolder(guard.Folders, root) {
			return errProviderInstallPredecessor
		}
		features := map[string]string{}
		for _, f := range receiptFeatures {
			state, err := installedProviderFeature(request.scope, old.Code, f.Feature)
			if err != nil {
				return errProviderInstallPredecessor
			}
			features[f.Provider] = state
		}
		p := providerInstallPredecessor{providerInstallHead: providerInstallHead{Schema: 1, Scope: request.scope, Installer: admitted, Begun: guard.Begun, Old: old,
			Incoming: providerInstallProduct{request.incoming, request.version, fileid.StripExtendedPathPrefix(root)}}, Features: features}
		if err := p.checkOldDeclarationRoster(); err != nil {
			return err
		}
		return writeProviderPredecessor(env, providerPredecessorPath(path, "pending"), p)
	})
}

func (p providerInstallPredecessor) checkOldDeclarationRoster() error {
	path := filepath.Join(p.Old.Root, "tools", installationDeclarationsDir)
	want := map[string]bool{}
	anyInstalled := false
	for provider, installed := range p.installedRoster() {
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
		return errProviderInstallPredecessor
	}
	defer folder.Close()
	entries, err := folder.File().ReadDir(len(want) + 1)
	if !errors.Is(err, io.EOF) && err != nil || len(entries) > len(want) {
		return errProviderInstallPredecessor
	}
	for _, entry := range entries {
		found := ""
		for name, installed := range want {
			if installed && identity.SamePathName(entry.Name(), name) {
				found = name
			}
		}
		if found == "" || !entry.Type().IsRegular() {
			return errProviderInstallPredecessor
		}
		delete(want, found)
	}
	for _, installed := range want {
		if installed {
			return errProviderInstallPredecessor
		}
	}
	return nil
}

func withProviderInstallExclusion(scope string, holder processIdentity, env exclusionEnv, use func(string, *upgradeExclusion, processIdentity) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), rights.DecisionReadBudget)
	defer cancel()
	path, unlock, err := env.lockScope(ctx, scope)
	if err != nil {
		return providerPredecessorStage("scope lock", err)
	}
	defer unlock()
	guard, _, err := env.load(scope)
	if err != nil || guard == nil {
		return providerPredecessorStage("exclusion", errors.Join(err, errors.New("no exclusion record")))
	}
	admitted, err := env.admittedUpgradeInstaller(path, guard)
	if err != nil {
		return providerPredecessorStage("admitted installer", err)
	}
	if !sameUpgradeInstaller(admitted, holder) {
		return providerPredecessorStage("admitted installer", fmt.Errorf("admitted %+v, caller %+v", admitted, holder))
	}
	return use(path, guard, admitted)
}

// providerPredecessorStage keeps the sentinel for callers and names the
// failed check and its cause for the installer actions log.
func providerPredecessorStage(stage string, cause error) error {
	if errors.Is(cause, errProviderInstallPredecessor) {
		return fmt.Errorf("%s: %w", stage, cause)
	}
	return fmt.Errorf("%w: %s: %w", errProviderInstallPredecessor, stage, cause)
}

func writeProviderPredecessor(env exclusionEnv, path string, p providerInstallPredecessor) error {
	data, err := json.Marshal(p)
	if err != nil || !p.valid() || len(data) > providerPredecessorLimit {
		return errProviderInstallPredecessor
	}
	return env.write(path, p.Scope, data)
}

func decodeProviderPredecessor(data []byte) (providerInstallPredecessor, error) {
	var p providerInstallPredecessor
	if len(data) > providerPredecessorLimit || json.Unmarshal(data, &p) != nil || !p.valid() {
		return providerInstallPredecessor{}, errProviderInstallPredecessor
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(canonical, data) {
		return providerInstallPredecessor{}, errProviderInstallPredecessor
	}
	return p, nil
}

func commitProviderInstallPredecessor(scope, incoming string) error {
	holder, err := installerIdentity()
	if err != nil {
		return err
	}
	env := systemExclusionEnv()
	return withProviderInstallExclusion(scope, holder, env, func(path string, guard *upgradeExclusion, admitted processIdentity) error {
		data, err := readProviderPredecessorFile(scope, "pending")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return providerPredecessorStage("read pending", err)
		}
		p, err := decodeProviderPredecessor(data)
		if err != nil {
			return providerPredecessorStage("decode pending", err)
		}
		if !p.mayCommit(scope, incoming, admitted, guard.Begun) {
			return providerPredecessorStage("pending installer", fmt.Errorf("staged by %+v at %s, committed by %+v at %s",
				p.Installer, p.Begun.Format(time.RFC3339Nano), admitted, guard.Begun.Format(time.RFC3339Nano)))
		}
		registered, err := readProviderInstallProduct(providerPredecessorInfo(scope), incoming)
		if err != nil {
			return providerPredecessorStage("incoming registration", err)
		}
		if !p.Incoming.same(registered) {
			return providerPredecessorStage("incoming registration", fmt.Errorf("staged %+v, registered %+v", p.Incoming, registered))
		}
		p.Runtime, err = providerPredecessorRuntimeFile(context.Background(), scope, registered.Root)
		if err != nil {
			return providerPredecessorStage("runtime file", err)
		}
		if err := writeProviderPredecessor(env, providerPredecessorPath(path, incoming), p); err != nil {
			return err
		}
		return env.remove(providerPredecessorPath(path, "pending"))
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
	return ok && (code == "pending" || productCodePattern.MatchString(code))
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
func retireProviderInstallPredecessors(scope string, holder processIdentity, env exclusionEnv) error {
	exclusion, err := env.path(scope)
	if err != nil {
		return err
	}
	if records, err := providerPredecessorRecords(filepath.Dir(exclusion)); err != nil || len(records) == 0 {
		return err
	}
	return withProviderInstallExclusion(scope, holder, env, func(path string, _ *upgradeExclusion, _ processIdentity) error {
		records, failure := providerPredecessorRecords(filepath.Dir(path))
		for _, record := range records {
			if err := env.remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
				failure = errors.Join(failure, fmt.Errorf("%s: %w", record, err))
			}
		}
		return failure
	})
}

func providerPredecessorRuntimeFile(ctx context.Context, scope, root string) (installedRuntimeFile, error) {
	path := filepath.Join(root, "tools", "openabstractions.exe")
	held, err := openHeldApplicationImage(ctx, fileid.Self, path)
	if err != nil {
		return installedRuntimeFile{}, err
	}
	defer held.Close()
	owners := trustedpath.MachineOwners()
	owners.Account = scope == "user"
	if err := trustedpath.CheckHandle(windows.Handle(held.file.Fd()), false, owners); err != nil {
		return installedRuntimeFile{}, err
	}
	if err := trustedpath.CheckExecutable(path, owners); err != nil {
		return installedRuntimeFile{}, err
	}
	return installedRuntimeFile{held.key, held.stamp.CreationTime.Nanoseconds()}, held.Recheck(ctx)
}

func readInstalledProviderPredecessor(ctx context.Context) (*predecessorProviderRoster, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	codes, err := installedCoreProducts()
	if err != nil || len(codes) > 8 {
		return nil, errProviderInstallPredecessor
	}
	return readProviderPredecessor(ctx, filepath.Dir(self), codes, msiProductInfoIn, readProviderPredecessorFile, providerPredecessorRuntimeFile)
}

func readProviderPredecessor(ctx context.Context, tools string, codes []string, info func(uintptr, string, string) (string, error), read func(string, string) ([]byte, error), image func(context.Context, string, string) (installedRuntimeFile, error)) (*predecessorProviderRoster, error) {
	var incoming providerInstallProduct
	var installedScope string
	installedCount := 0
	for _, scope := range [...]string{"machine", "user"} {
		for _, code := range codes {
			if ctx.Err() != nil || !productCodePattern.MatchString(code) {
				return nil, errProviderInstallPredecessor
			}
			registered, err := readProviderInstallProduct(func(code, property string) (string, error) {
				return info(providerInstallScope(scope), code, property)
			}, code)
			if errors.Is(err, errorUnknownProduct) {
				continue
			}
			if err != nil {
				return nil, errProviderInstallPredecessor
			}
			installedCount++
			if !identity.SamePathName(filepath.Join(registered.Root, "tools"), tools) {
				continue
			}
			if installedScope != "" {
				return nil, errProviderInstallPredecessor
			}
			incoming, installedScope = registered, scope
		}
	}
	if installedCount > 1 {
		return nil, errProviderInstallPredecessor
	}
	if installedScope == "" {
		return nil, nil
	}
	data, err := read(installedScope, incoming.Code)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	p, decodeErr := decodeProviderPredecessor(data)
	if err != nil || decodeErr != nil || p.Scope != installedScope || !p.Incoming.same(incoming) || !p.Runtime.valid() || ctx.Err() != nil {
		return nil, errProviderInstallPredecessor
	}
	// The installer can commit the incoming Core before removing the old
	// one. Two live generations still cannot supply the account's cutoff.
	if _, err := info(providerInstallScope(installedScope), p.Old.Code, "VersionString"); !errors.Is(err, errorUnknownProduct) {
		return nil, errProviderInstallPredecessor
	}
	current, err := image(ctx, installedScope, incoming.Root)
	if err != nil || current != p.Runtime || ctx.Err() != nil {
		return nil, errProviderInstallPredecessor
	}
	return &predecessorProviderRoster{tools: filepath.Join(p.Old.Root, "tools"), installed: p.installedRoster()}, nil
}

func readProviderPredecessorFile(scope, code string) ([]byte, error) {
	exclusion, err := exclusionPath(scope)
	if err != nil {
		return nil, err
	}
	path := providerPredecessorPath(exclusion, code)
	held, err := openExclusionRead(path)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	owners := trustedpath.MachineOwners()
	owners.Account = scope == "user"
	if err := trustedpath.CheckHandle(windows.Handle(held.File().Fd()), false, owners); err != nil {
		return nil, err
	}
	if err := checkProviderPredecessorPath(path, filepath.Dir(exclusion), scope, owners); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(held.File(), providerPredecessorLimit+1))
}

func checkProviderPredecessorPath(path, root, scope string, owners trustedpath.Owners) error {
	if scope == "machine" {
		return trustedpath.CheckFile(path, owners)
	}
	return trustedpath.CheckFileWithin(path, root, owners)
}
