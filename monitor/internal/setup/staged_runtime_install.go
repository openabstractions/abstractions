package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	identity "github.com/openabstractions/abstraction-identity"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// stagedRuntime is an engine package whose install runs through its
// provider program after Setup staged its download (product.EngineInstall
// StagedInstall "provider-runtime"). Setup unpacks its inputs, allocates the
// component root once, and has the provider build the runtime and its
// sandbox there.
type stagedRuntime struct {
	// component is the package's journal record.
	component string
	// provider is the provider the package ships, and pkg its engine
	// package ID.
	provider, pkg string
	// identity is the package's install identity, which names its folders.
	identity string
	// program is the provider program in the core's tools folder.
	program string
	// engine is the package's Setup engine and title its short name.
	engine AppID
	title  string
}

// stagedRuntimeCLIs replace a staged runtime's program run, by journal
// record; tests replace them.
var stagedRuntimeCLIs = map[string]func(context.Context, ...string) error{}

// stagedRuntimeOf is the staged runtime whose journal record is
// componentID, when its Setup engine declares the provider-runtime install.
func stagedRuntimeOf(componentID string) (stagedRuntime, bool) {
	in, ok := product.SetupFeatureInstall("", componentID)
	if !ok || in.StagedInstall != "provider-runtime" {
		return stagedRuntime{}, false
	}
	provider := packageUpdateProvider[componentID]
	installers := product.EngineInstallers()
	ids := make([]string, 0, len(installers))
	for id := range installers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if m, found := product.CatalogEnginePackage(id); found && m.Name == provider && installers[id].Program != "" {
			return stagedRuntime{component: componentID, provider: provider, pkg: id, identity: in.Identity,
				program: installers[id].Program, engine: AppID(in.Feature),
				title: stagedTitle(product.SetupEngine(provider).ComponentTitle)}, true
		}
	}
	return stagedRuntime{}, false
}

// stagedInstall reports whether componentID is a staged runtime.
func stagedInstall(componentID string) bool {
	_, ok := stagedRuntimeOf(componentID)
	return ok
}

// folders are the package's unpacked inputs, its component root beside
// them and its provider state folder in the account's OA folders.
func (rt stagedRuntime) folders(a Artifact) (inputs, component, state string, err error) {
	home, err := CurrentHome()
	if err != nil {
		return "", "", "", err
	}
	if home.Isolated {
		return "", "", "", errIsolatedProvider
	}
	if rt.identity == "" || a.InstallIdentity != rt.identity {
		return "", "", "", errors.New("unknown " + rt.component + " input identity")
	}
	inputs, err = installPath(a)
	return inputs, filepath.Join(filepath.Dir(inputs), "c"), filepath.Join(home.Data, "OA", "p", rt.identity), err
}

// sitePackages is the site-packages of the component at root, as the
// package's manifest names it.
func (rt stagedRuntime) sitePackages(root string) (string, error) {
	m, err := packageManifest(rt.provider, rt.pkg)
	if err != nil {
		return "", err
	}
	return manifestFolder(m, root, "site-packages")
}

// stagedRootMatches checks that root is the component root the journal
// recorded.
func stagedRootMatches(effect Effect, root string) error {
	if effect.ComponentRootKey == "" {
		return errors.New("Setup has no durable ownership of this component; the folder was preserved")
	}
	key, err := identity.FileKey(root)
	if err != nil || key != effect.ComponentRootKey {
		return errors.New("the component root was replaced or is missing; Setup preserved it")
	}
	return nil
}

// componentReady is a ready sandbox at root whose build's runtime files are
// all in place. Ready is reconciliation proof, not a claim that native
// execution or security qualification has passed.
func (rt stagedRuntime) componentReady(effect Effect, root string) (bool, error) {
	ready, err := rt.sandboxReady(effect, root)
	if err != nil || !ready {
		return false, err
	}
	return len(rt.missingRuntime(root)) == 0, nil
}

// installedReady is componentReady for a package an earlier release or an
// earlier Setup run already installed: its root and sandbox decide, and a
// runtime file it lacks keeps it registered with a log line. The next
// install or Retry places the file again at the same root.
func (rt stagedRuntime) installedReady(effect Effect, root string) (bool, error) {
	ready, err := rt.sandboxReady(effect, root)
	if err != nil || !ready {
		return false, err
	}
	if missing := rt.missingRuntime(root); len(missing) != 0 {
		slog.Warn("setup: {package} lacks runtime files until its next install: {files}", "component", "setup", "package", rt.pkg, "files", strings.Join(missing, ", "))
	}
	return true, nil
}

// missingRuntime are the runtime files the package's build for this
// computer places in its root that are absent or of another size, by
// path below root. A manifest that can't be read names none, with a log
// line.
func (rt stagedRuntime) missingRuntime(root string) []string {
	m, err := packageManifest(rt.provider, rt.pkg)
	if err != nil {
		slog.Warn("setup: the runtime files of {package} are not checked: {cause}", "component", "setup", "package", rt.pkg, "cause", err)
		return nil
	}
	return missingBuildRuntime(m, root, runtime.GOOS, runtime.GOARCH)
}

// missingBuildRuntime is missingRuntime for m's builds of goos and goarch.
func missingBuildRuntime(m *engine.EngineManifest, root, goos, goarch string) []string {
	if goos == "darwin" {
		goos = "macos"
	}
	if goarch == "amd64" {
		goarch = "x64"
	}
	var missing []string
	for _, b := range m.Builds {
		if b.OS != goos || b.Arch != goarch || b.Runtime == nil {
			continue
		}
		for _, f := range b.Runtime.Files {
			info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(f.Path)))
			if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
				missing = append(missing, f.Path)
			}
		}
	}
	return missing
}

// sandboxReady reads the component's sandbox manifest.
func (rt stagedRuntime) sandboxReady(effect Effect, root string) (bool, error) {
	if err := stagedRootMatches(effect, root); err != nil {
		return false, err
	}
	path, profile, err := rt.sandbox(root)
	if err != nil {
		return false, err
	}
	manifest, err := sandbox.ReadManifest(path)
	if errors.Is(err, sandbox.ErrNotInstalled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if manifest.Profile != profile {
		return false, fmt.Errorf("the sandbox at %s belongs to %s, not this component's profile %s", path, manifest.Profile, profile)
	}
	return manifest.Phase == sandbox.PhaseReady && manifest.SID != "", nil
}

// sandbox is the sandbox manifest of the component at root and the profile
// it must name, from the package manifest's folders and kit.
func (rt stagedRuntime) sandbox(root string) (path, profile string, err error) {
	m, err := packageManifest(rt.provider, rt.pkg)
	if err != nil {
		return "", "", err
	}
	if path, err = manifestFolder(m, root, "sandbox-manifest"); err != nil {
		return "", "", err
	}
	if m.Binding.Kit == nil {
		return "", "", fmt.Errorf("the %s package names no kit binding", m.Name)
	}
	var defaultRoot string
	if data, err := layout.AccountData(); err == nil {
		defaultRoot = filepath.Join(layout.EngineCacheRoot(data), rt.pkg)
	}
	profile, err = sandbox.RootProfile(rt.pkg, m.Binding.Kit.String(), root, defaultRoot)
	return path, profile, err
}

// operationLock is the one provider operation lock of the package, which
// its picture model operations hold too.
func (rt stagedRuntime) operationLock(journal Journal) string {
	return filepath.Join(filepath.Dir(journal.Path), "model-"+rt.pkg+".json.provider-op")
}

// run runs the package's provider program with Setup's fixed arguments.
func (rt stagedRuntime) run(ctx context.Context, args ...string) error {
	if cli := stagedRuntimeCLIs[rt.component]; cli != nil {
		return cli(ctx, args...)
	}
	return rt.runProgram(ctx, args...)
}

// runProgram runs the installed provider program from its package root,
// or from the tools folder where a core that carried it left it.
func (rt stagedRuntime) runProgram(ctx context.Context, args ...string) error {
	if err := providerHomeAllowed(); err != nil {
		return err
	}
	if status, err := EngineFeatureStatus(rt.engine); err != nil || !status.Installed {
		return errors.New("add the installed " + rt.title + " feature first")
	}
	panel, err := os.Executable()
	if err != nil {
		return err
	}
	command := childproc.Hidden(exec.CommandContext(ctx, installedEngineProgram(filepath.Dir(panel), AppID(rt.pkg), rt.program), args...))
	var failure cappedReply
	command.Stdout, command.Stderr = &failure, &failure
	if err := command.Run(); err != nil {
		return providerFailure(rt.title, failure.String(), err)
	}
	return nil
}

// allocateStagedRoot creates the component root once and records its file
// identity in component's journal effect.
func (j Journal) allocateStagedRoot(ctx context.Context, component string, expected State, root string) (State, bool, error) {
	effect := expected.Effects[component]
	if effect.ComponentRootKey != "" {
		return expected, false, stagedRootMatches(effect, root)
	}
	if err := identity.LocalPathContext(ctx, root); err != nil {
		return expected, false, err
	}
	// Mkdir is the atomic absence check; an existing personal root is kept.
	if err := os.Mkdir(root, 0700); err != nil {
		return expected, false, fmt.Errorf("existing component data is preserved: %w", err)
	}
	key, err := identity.FileKey(root)
	if err != nil {
		return expected, false, err
	}
	var saved State
	err = cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != expected.Plan.ID || state.ApprovedPlanID != state.Plan.ID || !reflect.DeepEqual(state.Effects[component], effect) || effect.Phase != Staged {
			return nil, errors.New("the component's approval changed during allocation; preserve the unrecorded root for inspection")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		current, err := identity.FileKey(root)
		if err != nil || current != key {
			return nil, errors.New("the allocated component root changed before its journal receipt")
		}
		effect.ComponentRootKey, effect.Revision = key, effect.Revision+1
		state.Effects[component] = effect
		saved = state
		return json.Marshal(state)
	})
	// A failed CAS leaves the folder untouched and never invokes the CLI.
	if err != nil {
		return expected, false, err
	}
	return saved, true, nil
}

// installStagedRuntime has the provider build the staged package's runtime
// under the package's provider operation lock.
func (r Runner) installStagedRuntime(ctx context.Context, rt stagedRuntime, state State, a Artifact, inputs string, explicitRetry bool) (State, error) {
	if r.crashAfter != nil {
		if err := r.crashAfter("before-staged-provider-operation"); err != nil {
			return state, err
		}
	}
	lock := ModelController{JournalPath: r.Journal.Path, OperationLock: rt.operationLock(r.Journal)}
	result := state
	err := lock.withProviderOperation(ctx, func() error {
		current, err := r.Journal.Load(ctx)
		if err != nil {
			return err
		}
		result = current
		if current.Plan.ID != state.Plan.ID || !reflect.DeepEqual(current.Effects[rt.component], state.Effects[rt.component]) {
			return errors.New("the component's approval changed while waiting; reload before retry")
		}
		result, err = r.installStagedRuntimeLocked(ctx, rt, current, a, inputs, explicitRetry)
		return err
	})
	return result, err
}

func (r Runner) installStagedRuntimeLocked(ctx context.Context, rt stagedRuntime, state State, a Artifact, inputs string, explicitRetry bool) (State, error) {
	current, err := r.Journal.ComponentArtifact(state, rt.component)
	_, planned := planComponent(state.Plan, rt.component)
	if err != nil || current != a || state.ApprovedPlanID != state.Plan.ID || !planned || state.Effects[rt.component].Phase != Staged || state.Effects[rt.component].Removing {
		return state, errors.New("approve the current fixed package plan first")
	}
	if ok, err := ArchiveInstalled(a, inputs); err != nil || !ok {
		return state, errors.New("the approved input tree changed")
	}
	want, component, providerState, err := rt.folders(a)
	if err != nil || !samePrivatePath(inputs, want) {
		return state, errors.New("the inputs differ from the fixed approved package path")
	}
	effect := state.Effects[rt.component]
	refill := false
	if effect.ComponentRootKey != "" {
		ready, err := rt.sandboxReady(effect, component)
		if err != nil {
			return state, err
		}
		missing := rt.missingRuntime(component)
		if ready && len(missing) == 0 {
			return state, nil
		}
		// A ready component that lost a runtime file gets it back at the
		// same root; the provider's install reuses everything else.
		refill = ready
		if refill {
			slog.Info("setup: {package} places its missing runtime files again: {files}", "component", "setup", "package", rt.pkg, "files", strings.Join(missing, ", "))
		}
	}
	if !refill && (effect.ComponentRootKey != "" || explicitRetry) {
		return state, fmt.Errorf("The files in %s can't be safely reused, so nothing was changed.", component)
	}
	if !refill {
		state, _, err = r.Journal.allocateStagedRoot(ctx, rt.component, state, component)
		if err != nil {
			return state, err
		}
	}
	if err := rt.run(ctx, "setup", "install", "--root", component, "--python-home", filepath.Join(inputs, "python"),
		"--wheels", filepath.Join(inputs, "wheels"), "--source", filepath.Join(inputs, "source", "infer"), "--state", providerState); err != nil {
		return state, err
	}
	ready, err := rt.componentReady(state.Effects[rt.component], component)
	if err != nil || !ready {
		return state, errors.New("the engine did not leave a same-root Ready component")
	}
	return state, nil
}

// ownedStagedRoot is the journal's approved staged package and its
// component root, while its inputs match their receipt and the root its
// recorded identity.
func (j Journal) ownedStagedRoot(ctx context.Context, rt stagedRuntime) (State, Artifact, string, error) {
	state, err := j.Load(ctx)
	if err != nil {
		return state, Artifact{}, "", err
	}
	a, err := j.ComponentArtifact(state, rt.component)
	_, planned := planComponent(state.Plan, rt.component)
	if err != nil || state.ApprovedPlanID != state.Plan.ID || !planned || !slices.Contains([]Phase{Staged, Checked, Installed}, state.Effects[rt.component].Phase) {
		return state, a, "", errors.New("Setup has no current approved installation of " + rt.component)
	}
	inputs, root, _, err := rt.folders(a)
	if err != nil {
		return state, a, "", err
	}
	if ok, err := archiveInstalled(a, inputs); err != nil || !ok {
		return state, a, "", errors.New("the journal-owned input package changed")
	}
	if err := stagedRootMatches(state.Effects[rt.component], root); err != nil {
		return state, a, "", err
	}
	return state, a, root, nil
}
