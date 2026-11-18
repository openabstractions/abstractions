package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstraction-storage/go/layout"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// OA's own llama.cpp engine serves the GGUF models in the person's stores
// from one standing declaration.
// When no model host is declared, the runtime writes it on the first
// inventory read that finds a chat GGUF, as it repairs its other records:
// OA's signed modelhostd from the per-machine install folder, the pinned
// llama.cpp release it stages from its own bundle, and residencyd beside it
// as its lender. From then on reconcileModelHost keeps its allowlist in step
// with the stores, as it does for a host the person declared.
//
// The person keeps the last word. A model they removed stays removed
// (modelHostRemovals), and once they withdraw or disable the model host the
// runtime writes it again only after they declare it themselves
// (modelHostWithdrawnFile).

// declaredByStanding is the declarer the runtime records on the standing
// declaration, a word no caller can be bound to.
const declaredByStanding = "standing"

// modelHostWithdrawnFile records that the person withdrew the model host;
// the runtime then writes no standing declaration.
const modelHostWithdrawnFile = "modelhost-withdrawn.json"

// standingInstallFolder is the per-machine folder the standing declaration's
// programs come from; a test replaces it.
var standingInstallFolder = func() string {
	folders := standingInstallFolders()
	if len(folders) == 0 {
		return ""
	}
	return folders[0]
}

// standingEngine is the pinned llama.cpp program in its engine cache folder,
// where modelhostd stages it from the bundle beside it; a test replaces it.
var standingEngine = func() (string, error) {
	pin, ok := modelhost.PinnedEngine(runtime.GOOS, runtime.GOARCH)
	if !ok || pin.Release == "" || pin.Program == "" {
		return "", errors.New("no llama.cpp release is pinned for this platform")
	}
	dir, err := layout.DefaultEngineDir("llama.cpp", pin.Release)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, pin.Program), nil
}

// standingEngineInstall stages the pinned engine from the bundle that ships
// beside modelhostd into the folder engine names, through modelhostd engine
// install --bundle, the command the Panel's Setup runs; modelhostd proves the
// bundle against its pin and records the engine in state, or in its default
// state folder for "". A test replaces it.
var standingEngineInstall = func(ctx context.Context, modelhostd, engine, state string) error {
	pin, ok := modelhost.PinnedEngine(runtime.GOOS, runtime.GOARCH)
	if !ok || pin.Bundle.Name == "" {
		return errors.New("no bundled llama.cpp engine is pinned for this platform")
	}
	bundle := modelhost.LocalCopy(filepath.Dir(modelhostd), modelhost.ChatPackage, pin.Bundle.Name)
	if _, err := os.Lstat(bundle); err != nil {
		return fmt.Errorf("the bundled engine %s is absent: %w", bundle, err)
	}
	args := []string{"engine", "install", "--bundle", bundle, "--dir", filepath.Dir(engine)}
	if state != "" {
		args = append(args, "--state", state)
	}
	_, err := runModelHostContext(ctx, modelhostd, args)
	return err
}

// ensureStandingEngine installs the pinned engine before the runtime declares
// or keeps a model host on it, when its folder is missing. An existing folder
// is left alone: modelhostd proves and repairs it at each start. The install
// runs within ctx. A failed one logs its line and the declaration goes ahead;
// the model host then answers its own engine word.
func (p *runtimeProviders) ensureStandingEngine(ctx context.Context, modelhostd, engine, state string) {
	if pinned, err := standingEngine(); err != nil || !identity.SamePathName(engine, pinned) || modelhostd == "" {
		return
	}
	folder := filepath.Dir(engine)
	if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	line := fmt.Errorf("runtime model host: installed the bundled engine in %s", folder)
	if err := standingEngineInstall(ctx, modelhostd, engine, state); err != nil {
		line = fmt.Errorf("runtime model host: the pinned engine was not installed in %s: %w", folder, err)
	}
	if p.report != nil {
		p.report(line)
	}
}

// installedProgram is name's program in the per-machine install folder, or ""
// when that folder holds no such file.
func installedProgram(name string) string {
	folder := standingInstallFolder()
	if folder == "" {
		return ""
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(folder, name)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return identity.CanonicalProgramPath(path)
}

// standingDeclaration reports a declaration the runtime wrote as the
// standing model host or its lender: declared by the runtime, under one of
// those two names, for OA's program from the per-machine install folder.
func standingDeclaration(f providerFile) bool {
	if f.DeclaredBy != declaredByStanding || f.Source != declarationSourceOperator {
		return false
	}
	var want string
	switch f.Declaration.Name {
	case modelHostName:
		want = installedProgram("modelhostd")
	case residencyName:
		want = installedProgram(residencyProgram)
	default:
		return false
	}
	return want != "" && identity.SameSubjectProgram(f.Declaration.Program, want)
}

// modelHostWithdrawn reports the person's withdrawal record.
func (p *runtimeProviders) modelHostWithdrawn() (bool, []byte, error) {
	if p.withdrawnPath == "" {
		return false, nil, nil
	}
	raw, err := os.ReadFile(p.withdrawnPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return true, nil, err
	}
	return true, raw, nil
}

// recordModelHostWithdrawn keeps the withdrawal record in step with one edit
// of the model host a person or an app made through the registry.
func (p *runtimeProviders) recordModelHostWithdrawn(ctx context.Context, withdrawn bool) error {
	// Providers without a state folder keep no withdrawal record.
	if p.withdrawnPath == "" {
		return nil
	}
	held, raw, err := p.modelHostWithdrawn()
	if err != nil || held == withdrawn {
		return err
	}
	var value any
	if withdrawn {
		value = map[string]any{"withdrawn_unix_ms": time.Now().UnixMilli()}
	}
	return providerMutator(ctx, nil)(p.withdrawnPath, raw, value)
}

// declareStandingModelHost writes the standing model host, and its lender
// when none is declared, for the chat GGUFs composed holds. It writes
// nothing while any model host declaration exists, disabled ones included,
// after the person withdrew it, outside an installed runtime, or without OA's programs in the per-machine
// install folder. It answers what it wrote, for the report.
func (p *runtimeProviders) declareStandingModelHost(ctx context.Context, files []providerFile, revision string, composed storageservice.ComposedInventory) (string, error) {
	if slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == modelHostName }) {
		return "", nil
	}
	// Only an installed runtime, one reading Setup's declarations, keeps the
	// standing model host.
	if p.installation == "" {
		return "", nil
	}
	if withdrawn, _, err := p.modelHostWithdrawn(); withdrawn || err != nil {
		return "", err
	}
	program := installedProgram("modelhostd")
	if program == "" {
		return "", nil
	}
	removed, _, err := p.modelHostRemovals()
	if err != nil {
		return "", fmt.Errorf("model host removals: %w", err)
	}
	complete, found := discoveredModels(composed)
	next := reconcileHosted(nil, complete, found, removed, listedObjects(composed))
	if len(next) == 0 {
		return "", nil
	}
	engine, err := standingEngine()
	if err != nil {
		return "", err
	}
	programs, err := modelHostRuntimePrograms()
	if err != nil {
		return "", err
	}
	p.ensureStandingEngine(ctx, program, engine, "")
	settings := hostSettings{program: program, endpoint: modelHostName, engine: engine}
	list := wire.DeclarationList{Outcome: wire.DeclarationListOutcomePage, Revision: revision}
	for _, f := range files {
		if !f.Disabled {
			list.Declarations = append(list.Declarations, wire.DeclarationState{Declaration: f.Declaration.wire()})
		}
	}
	settings.configs = hostStoreConfigs(list, nil, next)
	var writes []wire.Declaration
	if !slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == residencyName }) {
		if lender := residencyDeclaration(settings, residencyBorrowers(list, program)); lender != nil && installedProgram(residencyProgram) != "" &&
			identity.SameSubjectProgram(lender.Program, installedProgram(residencyProgram)) {
			writes = append(writes, *lender)
		}
	}
	writes = append(writes, modelHostDeclaration(settings, next, programs))
	for _, d := range writes {
		file := providerFile{Version: providerFileVersion, Declaration: declarationOf(d), DeclaredBy: declaredByStanding, DeclaredAt: time.Now().UnixMilli()}
		if field := validProviderDeclaration(file.Declaration); field != "" {
			return "", fmt.Errorf("standing %s declaration: invalid %s", d.Name, field)
		}
		change := p.add(revision, file)
		if change.Outcome != wire.DeclarationEditOutcomeApplied {
			return "", fmt.Errorf("standing %s declaration: %s %s", d.Name, change.Outcome, change.Reason)
		}
		revision = change.Revision
	}
	return "declared " + hostedChange(nil, next), nil
}
