package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/go/recordfile"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// HealthCheck decides whether a staged package version may be activated. It
// returns an *UnhealthyError for a definitive refusal; any other error leaves
// the version staged for another attempt.
type HealthCheck func(ctx context.Context, componentID string, a Artifact, root string) error

type UnhealthyError struct{ Reason string }

func (e *UnhealthyError) Error() string { return e.Reason }

func unhealthy(format string, args ...any) error {
	return &UnhealthyError{Reason: fmt.Sprintf(format, args...)}
}

// packageUpdateProvider maps a shipped or historical engine component to
// its compiled controller. The compiled choice survives an unavailable
// release pin and remains the owner of retained and retired effects.
var packageUpdateProvider = func() map[string]string {
	providers := map[string]string{}
	for _, choice := range compiledCatalog().Choices {
		if choice.Host != "" && len(choice.Components) == 1 {
			providers[choice.Components[0]] = choice.Host
		}
	}
	return providers
}()

// packageLifecycle defines the provider operations that surround Setup's
// Staged, Checked, Installed and Retired receipt transitions.
type packageLifecycle struct {
	health        func(context.Context, Artifact, string) error
	activate      func(context.Context, Runner, Artifact, Effect) error
	afterActivate string
}

var providerPackageLifecycles = map[string]packageLifecycle{
	selectionProviderID: selectionProviderPackageLifecycle,
}

func packageLifecycleFor(componentID string) packageLifecycle {
	return providerPackageLifecycles[packageUpdateProvider[componentID]]
}

// firstInstallChecked names the packages that also pass Staged and Checked
// on their first installation.
func firstInstallChecked(componentID string) bool {
	if testPackageKinds[componentID] != nil || packageLifecycleFor(componentID).health != nil {
		return true
	}
	switch packageUpdateProvider[componentID] {
	case theNoiseProviderID, pyTorchProviderID:
		return true
	default:
		return false
	}
}

// packageHealth is the health check of each package kind. It reads the
// receipt-verified tree and runs none of the package's programs.
func packageHealth(ctx context.Context, componentID string, a Artifact, root string) error {
	if check := packageLifecycleFor(componentID).health; check != nil {
		return check(ctx, a, root)
	}
	if check := testPackageKinds[componentID]; check != nil {
		return check(a, root)
	}
	return unhealthy("no health check is defined for %s", componentID)
}

func readPackageJSON(path string, target any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return errors.New("not a small regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func regularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return nil
}

// checkChange holds an update to what the installed version required: a new
// folder and the same install handler, and therefore the same caller rights
// (a per-user archive needs no elevation and is activated by the same
// account).
func (r Runner) checkChange(componentID string, a, retained Artifact) error {
	if sameVersionFolder(a, retained) {
		return errors.New("the new package reuses the installed version's folder; a changed package needs a new version")
	}
	if a.Action != retained.Action || a.Action != "archive_per_user" {
		return errors.New("the new package needs different install rights than the installed one; Setup keeps the rights the install required")
	}
	return nil
}

// sameVersionFolder reports whether two pins install into one folder.
// Windows folder names ignore case.
func sameVersionFolder(a, b Artifact) bool {
	return a.InstallIdentity == b.InstallIdentity && foldName(a.Version) == foldName(b.Version)
}

// checkHealth runs the package's health check on a staged update. A refused
// version is retired; the earlier version stays active.
func (r Runner) checkHealth(ctx context.Context, state State, componentID string, a Artifact, effect Effect) (Status, error) {
	if isCheckedEngine(componentID) {
		return r.status(ctx, state), checkedStepRefusal(a)
	}
	root, err := installPath(a)
	if err != nil {
		return r.status(ctx, state), err
	}
	check := r.healthCheck
	provider := packageUpdateProvider[componentID]
	if check == nil && provider == pyTorchProviderID {
		state, err = r.preparePyTorchComponent(ctx, state, a, root)
		if err != nil {
			return r.status(ctx, state), err
		}
		effect = state.Effects[componentID]
		check = func(context.Context, string, Artifact, string) error { return nil }
	}
	if check == nil {
		check = packageHealth
	}
	err = check(ctx, componentID, a, root)
	var refused *UnhealthyError
	if errors.As(err, &refused) {
		reason := "the new version failed its health check: " + refused.Reason
		return r.rejectStagedUpdate(ctx, state, componentID, effect, reason)
	}
	if err != nil {
		return r.status(ctx, state), fmt.Errorf("health check did not finish; the update stays staged: %w", err)
	}
	if r.crashAfter != nil {
		if err := r.crashAfter("health"); err != nil {
			return Status{}, err
		}
	}
	state, err = r.Journal.Update(ctx, state.Plan.ID, componentID, effect, Effect{Phase: Checked})
	if err != nil {
		return Status{}, err
	}
	return r.status(ctx, state), nil
}

// rejectStagedUpdate keeps the active receipt and retires the candidate
// after a definitive provider or health refusal.
func (r Runner) rejectStagedUpdate(ctx context.Context, state State, componentID string, effect Effect, reason string) (Status, error) {
	state, updateErr := r.Journal.Update(ctx, state.Plan.ID, componentID, effect, Effect{Phase: Failed, Reason: reason})
	if updateErr != nil {
		return Status{}, updateErr
	}
	return r.status(ctx, state), &UnhealthyError{Reason: reason}
}

// activate makes the checked version the active one. It rechecks what the
// install required and the staged receipt, since a restart may lie between
// the health check and activation.
func (r Runner) activate(ctx context.Context, state State, componentID string, a Artifact, effect Effect) (Status, error) {
	if isCheckedEngine(componentID) {
		return r.status(ctx, state), checkedStepRefusal(a)
	}
	if effect.Retained != nil {
		if err := r.checkChange(componentID, a, *effect.Retained); err != nil {
			return r.status(ctx, state), err
		}
	} else if a.Action != "archive_per_user" {
		return r.status(ctx, state), errors.New("this package has no fixed installer handler")
	}
	root, err := installPath(a)
	if err != nil {
		return r.status(ctx, state), err
	}
	installed, err := ArchiveInstalled(a, root)
	if err != nil {
		return r.status(ctx, state), err
	}
	if !installed {
		reason := "the checked version changed before activation"
		state, err = r.Journal.Update(ctx, state.Plan.ID, componentID, effect, Effect{Phase: Failed, Reason: reason})
		if err != nil {
			return Status{}, err
		}
		return r.status(ctx, state), &UnhealthyError{Reason: reason}
	}
	if packageUpdateProvider[componentID] == pyTorchProviderID {
		_, component, _, _, err := pyTorchFolders(a)
		if err != nil {
			return r.status(ctx, state), err
		}
		ready, err := pyTorchComponentReady(effect, component)
		if err != nil || !ready {
			return r.status(ctx, state), errors.New("the original PyTorch component changed before activation; preserve it for inspection")
		}
	}
	// The provider's binding moves before Setup commits Installed. A first
	// install leaves that binding to the provider's normal configuration.
	lifecycle := packageLifecycleFor(componentID)
	if lifecycle.activate != nil && effect.Retained != nil {
		err := lifecycle.activate(ctx, r, a, effect)
		if refused, ok := err.(*UnhealthyError); ok {
			return r.rejectStagedUpdate(ctx, state, componentID, effect, refused.Reason)
		}
		if err != nil {
			return r.status(ctx, state), err
		}
		if r.crashAfter != nil && lifecycle.afterActivate != "" {
			if err := r.crashAfter(lifecycle.afterActivate); err != nil {
				return Status{}, err
			}
		}
	}
	reason := "installed after its health check"
	if effect.Retained != nil {
		reason = "updated after its health check"
	}
	state, err = r.Journal.Update(ctx, state.Plan.ID, componentID, effect, Effect{Phase: Installed, Reason: reason})
	if err != nil {
		return Status{}, err
	}
	return r.status(ctx, state), nil
}

// retire reports Setup's current state. Earlier files stay on disk.
func (r Runner) retire(ctx context.Context, state State) (Status, error) {
	return r.status(ctx, state), nil
}

// keptFileNotes is a private Setup display. A journal entry alone cannot
// say that a folder still occupies disk space.
func (r Runner) keptFileNotes(component Component, entries []Artifact, seen map[string]bool) []string {
	var notes []string
	if len(entries) == 0 {
		return notes
	}
	name := component.Title
	if title, ok := product.EngineTitle(packageUpdateProvider[component.ID]); ok {
		name = title
	}
	catalog := r.Journal.catalog()
	for _, retired := range entries {
		if !catalog.knownInstallArtifact(component.ID, retired) {
			continue
		}
		root, err := installPath(retired)
		if err != nil {
			continue
		}
		for _, path := range []string{root, filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")} {
			key := foldName(path)
			if seen[key] {
				continue
			}
			hold, err := programfiles.HoldDirectory(path)
			if err != nil {
				continue
			}
			notes = append(notes, fmt.Sprintf("Old %s files were kept at %s. They still use disk space.", name, path))
			seen[key] = true
			//unchecked: a read-only display hold, with no writes to finish
			hold.Release()
		}
	}
	return notes
}

func (r Runner) droppedKeptFileNotes(dropped map[string][]Artifact, seen map[string]bool) []string {
	var notes []string
	if len(dropped) == 0 {
		return notes
	}
	catalog := r.Journal.catalog()
	for _, id := range slices.Sorted(maps.Keys(dropped)) {
		if component, ok := catalog.component(id); ok {
			notes = append(notes, r.keptFileNotes(component, dropped[id], seen)...)
		}
	}
	return notes
}

// removePackageTree deletes the files of one installed version that still
// match its receipt and returns how many other files it kept. The tree first
// moves to a sibling name, which Windows refuses while a program in it runs.
// Files the person added or changed stay, restored to the version's folder.
// An interrupted removal resumes from the sibling.
func removePackageTree(a Artifact, root string) (int, error) {
	return removePackageTreeContext(context.Background(), a, root)
}

// renameAside moves a version's folder to its removal sibling. Antivirus
// and indexers open a new folder's files for a moment; the move is tried
// again while something holds a file in it, within ctx's deadline.
func renameAside(ctx context.Context, root, aside string) error {
	return recordfile.RetryHeld(ctx, root, func() error { return os.Rename(root, aside) })
}

func removePackageTreeContext(ctx context.Context, a Artifact, root string) (int, error) {
	aside := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")
	if _, err := os.Lstat(root); err == nil {
		if _, err := os.Lstat(aside); !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("%s holds files from an unfinished removal of this version, and the version's folder exists again; move what you need out of %s, delete it, then retry", aside, aside)
		}
		if _, err := matchingReceiptContext(ctx, a, root); errors.Is(err, fs.ErrNotExist) {
			// An earlier removal finished and restored only kept files.
			return countFiles(root)
		} else if err != nil {
			return 0, err
		}
		if err := renameAside(ctx, root, aside); err != nil {
			return 0, fmt.Errorf("the version is in use or locked; close it and retry: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	} else if info, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	} else if info.Mode().Type() != fs.ModeDir {
		// A junction or link is no folder this removal moved aside.
		return 0, fmt.Errorf("%s is not a folder from this removal; remove it, then retry", aside)
	}
	// An engine folder a provider installed in the version, such as
	// the selection provider's package folder, is read-only for the account (inference
	// CONTRACT.md INF-F3); it is given back before its files go. The move to
	// the sibling name proved that nothing in the version ran.
	receipt, err := matchingReceiptContext(ctx, a, aside)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if err := programfiles.UnlockWithin(aside); err != nil {
		return 0, fmt.Errorf("the engine folders in %s could not be made removable: %w", aside, err)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// The receipt goes last; only kept files remain.
	case err != nil:
		return 0, err
	default:
		reportProgress(ctx, 0, len(receipt.Files))
		for i, file := range receipt.Files {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			if i%100 == 0 {
				reportProgress(ctx, i, len(receipt.Files))
			}
			if verifyInstalledPath(aside, file.Path) != nil {
				continue
			}
			target := filepath.Join(aside, filepath.FromSlash(file.Path))
			if same, err := fileMatches(target, file); err != nil || !same {
				continue
			}
			if err := os.Remove(target); err != nil {
				return 0, err
			}
		}
		reportProgress(ctx, len(receipt.Files), len(receipt.Files))
		removeEmptyDirectories(aside)
		if err := os.Remove(filepath.Join(aside, archiveMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	removeEmptyDirectories(aside)
	kept, err := countFiles(aside)
	if err != nil {
		return 0, err
	}
	if kept == 0 {
		if err := os.Remove(aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		return 0, nil
	}
	if err := os.Rename(aside, root); err != nil {
		return kept, fmt.Errorf("%d files you added or changed are in %s and could not move back to %s; move what you need out of %s, delete it, then retry: %w",
			kept, aside, root, aside, err)
	}
	return kept, nil
}

func countFiles(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			count++
		}
		return nil
	})
	return count, err
}

func matchingReceipt(a Artifact, root string) (archiveReceipt, error) {
	return matchingReceiptContext(context.Background(), a, root)
}

func matchingReceiptContext(ctx context.Context, a Artifact, root string) (archiveReceipt, error) {
	markerPath := filepath.Join(root, archiveMarker)
	info, err := os.Lstat(markerPath)
	if err != nil {
		return archiveReceipt{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return archiveReceipt{}, errors.New("the version's install receipt is not a regular file; nothing was removed")
	}
	data, err := os.ReadFile(markerPath)
	if err != nil {
		return archiveReceipt{}, err
	}
	var receipt archiveReceipt
	if err := json.Unmarshal(data, &receipt); err != nil || receipt.Format != 2 ||
		!strings.EqualFold(receipt.ArtifactSHA256, a.SHA256) || receipt.Version != a.Version || receipt.InstallIdentity != a.InstallIdentity {
		return archiveReceipt{}, errors.New("the folder's install receipt names another package; nothing was removed")
	}
	if err := receiptHasExpectedRoster(ctx, a, receipt); err != nil {
		return archiveReceipt{}, err
	}
	for _, file := range receipt.Files {
		if !safeMemberPath(file.Path) || foldName(file.Path) == foldName(archiveMarker) {
			return archiveReceipt{}, errors.New("the folder's install receipt is unsafe; nothing was removed")
		}
	}
	return receipt, nil
}

func fileMatches(path string, record archiveFileRecord) (bool, error) {
	input, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != record.Size {
		return false, err
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, input); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), record.SHA256), nil
}

// removeEmptyDirectories removes empty directories below root, deepest first,
// and never follows a link.
func removeEmptyDirectories(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && current != root {
			dirs = append(dirs, current)
		}
		return nil
	})
	slices.SortFunc(dirs, func(a, b string) int { return len(b) - len(a) })
	for _, dir := range dirs {
		_ = os.Remove(dir) // fails, and keeps the directory, while it holds anything
	}
}
