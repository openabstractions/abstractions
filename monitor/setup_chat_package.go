package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// modelHostPrograms are the core programs ModelHost Setup runs: the
// inventory provider that reads a chosen model folder.
type modelHostPrograms struct {
	Inventory string
}

// modelHostEngineState is the chat engine as the Panel shows it: Staged
// when an installed engine package serves chat and its provider is
// registered, with the package root as Path.
type modelHostEngineState struct {
	Staged         bool                    `json:"staged"`
	Path           string                  `json:"path,omitempty"`
	Reason         string                  `json:"reason,omitempty"`
	Approval       string                  `json:"approval,omitempty"`
	ApprovalDigest string                  `json:"approval_digest,omitempty"`
	Bundled        modelHostBundledArchive `json:"bundled"`
}

// modelHostBundledArchive is the chat package's set-up step the Panel
// offers: Available when the chat package can be installed or its provider
// waited for, with the digest the step's confirmation names.
type modelHostBundledArchive struct {
	Available      bool   `json:"available"`
	Name           string `json:"name,omitempty"`
	Size           int64  `json:"size,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	Approval       string `json:"approval,omitempty"`
	ApprovalDigest string `json:"approval_digest,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// chatPackage is the installed engine package that serves chat, with its
// chat provider facet.
type chatPackage struct {
	setup.InstalledEnginePackage
	Provider string
}

// enginePackagesFolder is <core tools>/engines of the installation this
// Panel runs from.
func (p *servicePanel) enginePackagesFolder() (string, error) {
	if p.enginePackagesDir != nil {
		return p.enginePackagesDir()
	}
	program, err := p.modelHostExecutable()
	if err != nil {
		return "", err
	}
	tools, ok := setup.InstalledTools(program)
	if !ok {
		return "", errors.New("open the installed OpenAbstractions Panel to use ModelHost Setup")
	}
	return setup.EnginePackagesFolder(tools), nil
}

// installedChatPackage is the installed package that serves chat, false
// when none does: a package root the core's installer placed under the
// engines folder, else the package root of the provider Setup recorded,
// found through the runtime's registration of that provider.
func (p *servicePanel) installedChatPackage(ctx context.Context) (chatPackage, bool, error) {
	folder, err := p.enginePackagesFolder()
	if err != nil {
		return chatPackage{}, false, err
	}
	packages := setup.InstalledEnginePackages(folder)
	if _, _, ok := setup.ServingPackage(packages, setup.ChatService); !ok {
		if recorded, ok := p.recordedChatPackage(); ok {
			if program, ok := p.registeredProgram(ctx, recorded.Provider); ok {
				if pkg, ok := setup.ReadInstalledEnginePackage(filepath.Dir(program)); ok {
					packages = append(packages, pkg)
				}
			}
		}
	}
	pkg, facet, ok := setup.ServingPackage(packages, setup.ChatService)
	return chatPackage{InstalledEnginePackage: pkg, Provider: facet.Name}, ok, nil
}

// placedEnginePackage is the one engine installer's answer: the package
// root it placed or found, and the name of the provider it declares.
type placedEnginePackage struct {
	Folder   string `json:"folder"`
	Provider string `json:"provider"`
}

// recordedEnginePackage is what Setup keeps of that answer: the catalogue
// package and its provider's name. The folder is read again from the
// registration, since a later MSI may place the same package elsewhere.
type recordedEnginePackage struct {
	Package  string `json:"package"`
	Provider string `json:"provider"`
}

// registeredProgram is the program the runtime registers for provider.
func (p *servicePanel) registeredProgram(ctx context.Context, provider string) (string, bool) {
	list, err := p.providerList(ctx)
	if err != nil {
		slog.Warn("the list of registered engines is not read: {cause}", "component", "model hosting", "cause", err)
		return "", false
	}
	for _, state := range list.Declarations {
		if state.Declaration.Name == provider && filepath.IsAbs(state.Declaration.Program) {
			return state.Declaration.Program, true
		}
	}
	return "", false
}

// chatPackageRecord is where Setup records the installer's answer for the
// chat package, beside its other ModelHost records.
func (p *servicePanel) chatPackageRecord() (string, bool) {
	if p.chatPackageRecordPath != "" {
		return p.chatPackageRecordPath, true
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		return "", false
	}
	return filepath.Join(modelHostBase(home), "chat-package.json"), true
}

// recordedChatPackage is the recorded installer answer; a missing or
// damaged record is none, a damaged one with one log line.
func (p *servicePanel) recordedChatPackage() (recordedEnginePackage, bool) {
	path, ok := p.chatPackageRecord()
	if !ok {
		return recordedEnginePackage{}, false
	}
	var recorded recordedEnginePackage
	if err := readModelHostRecord(path, &recorded); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("the chat package record {path} is not read: {cause}", "component", "model hosting", "path", path, "cause", err)
		}
		return recordedEnginePackage{}, false
	}
	return recorded, recorded.Provider != ""
}

// installEnginePackage runs the one engine installer for the catalogue's
// package pkg, which takes the package's local copy first and the
// catalogue's address second and answers where the package root is. The
// answer is recorded for later reads. A test replaces the installer.
func (p *servicePanel) installEnginePackage(ctx context.Context, pkg setup.CatalogPackage) (placedEnginePackage, error) {
	var raw []byte
	var err error
	if p.enginePackageInstaller != nil {
		raw, err = p.enginePackageInstaller(ctx, pkg)
	} else {
		raw, err = p.modelHostOpenAbstractions(ctx, "engine", "install", pkg.Name, "--json")
	}
	if err != nil {
		return placedEnginePackage{}, err
	}
	// Progress lines come first; the answer is the last line.
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var placed placedEnginePackage
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &placed); err != nil || placed.Provider == "" || !filepath.IsAbs(placed.Folder) {
		return placedEnginePackage{}, fmt.Errorf("the engine installer's answer names no package folder and engine: %s", strings.TrimSpace(string(raw)))
	}
	path, ok := p.chatPackageRecord()
	if !ok {
		return placed, nil
	}
	data, err := json.Marshal(recordedEnginePackage{Package: pkg.Name, Provider: placed.Provider})
	if err == nil {
		err = writeModelHostRecord(path, data)
	}
	if err != nil {
		slog.Warn("the chat package record {path} is not written: {cause}", "component", "model hosting", "path", path, "cause", err)
	}
	return placed, nil
}

// ensureChatPackage makes chat's engine package ready: an installed package
// that serves chat, else the catalogue's default chat package installed by
// the one installer; then its chat provider registered on the runtime.
// A package the installer could not supply is a setup.EngineMissing whose
// sentence names the package's title and size from the catalogue.
func (p *servicePanel) ensureChatPackage(ctx context.Context) (chatPackage, error) {
	pkg, ok, err := p.installedChatPackage(ctx)
	if err != nil {
		return chatPackage{}, err
	}
	if !ok {
		def, found := setup.DefaultEnginePackage(setup.ModalityChat)
		if !found {
			return chatPackage{}, errors.New("the engine catalogue names no package for chat")
		}
		placed, installErr := p.installEnginePackage(ctx, def)
		if installErr == nil {
			var root setup.InstalledEnginePackage
			if root, ok = setup.ReadInstalledEnginePackage(placed.Folder); ok {
				_, facet, serves := setup.ServingPackage([]setup.InstalledEnginePackage{root}, setup.ChatService)
				ok = serves
				pkg = chatPackage{InstalledEnginePackage: root, Provider: facet.Name}
			}
		}
		if !ok {
			if installErr == nil {
				installErr = fmt.Errorf("the installer placed no package that serves chat for %s", def.Name)
			}
			slog.Warn("installing {def}: {cause}", "component", "model hosting", "def", def.Name, "cause", installErr)
			return chatPackage{}, &setup.EngineMissing{
				Sentence: setup.EngineNotDownloaded(setup.NeedChat, def.Title, setup.AppsBytes(def.Download.Bytes)), Cause: installErr}
		}
	}
	return pkg, p.awaitChatProvider(ctx, pkg)
}

// chatProviderPoll is how often the provider list is read while the
// package's provider registers.
const chatProviderPoll = 250 * time.Millisecond

// awaitChatProvider waits, within ctx, until the runtime lists pkg's chat
// provider with pkg's program.
func (p *servicePanel) awaitChatProvider(ctx context.Context, pkg chatPackage) error {
	for {
		registered, err := p.chatProviderRegistered(ctx, pkg)
		if registered {
			return nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = fmt.Errorf("the runtime has not registered %s from %s", pkg.Provider, pkg.Name)
			}
			return errors.Join(ctx.Err(), err)
		case <-time.After(chatProviderPoll):
		}
	}
}

// chatProviderRegistered reports whether the runtime lists pkg's chat
// provider with pkg's program.
func (p *servicePanel) chatProviderRegistered(ctx context.Context, pkg chatPackage) (bool, error) {
	list, err := p.providerList(ctx)
	if err != nil {
		return false, err
	}
	for _, state := range list.Declarations {
		if state.Declaration.Name == pkg.Provider && (state.Declaration.Program == pkg.Program || identity.SameSubjectProgram(state.Declaration.Program, pkg.Program)) {
			return true, nil
		}
	}
	return false, nil
}

// chatEngineState is the chat engine's state for the Panel.
func (p *servicePanel) chatEngineState(ctx context.Context) modelHostEngineState {
	pkg, ok, err := p.installedChatPackage(ctx)
	state := modelHostEngineState{}
	if err != nil {
		state.Reason = err.Error()
		return state
	}
	if !ok {
		def, found := setup.DefaultEnginePackage(setup.ModalityChat)
		if !found {
			state.Reason = "the engine catalogue names no package for chat"
			return state
		}
		state.Bundled = chatPackageStep(def.Name, def.Download.Bytes, def.Download.SHA256)
		return state
	}
	state.Path = pkg.Root
	if registered, err := p.chatProviderRegistered(ctx, pkg); registered {
		state.Staged = true
		return state
	} else if err != nil {
		state.Reason = err.Error()
	}
	state.Bundled = chatPackageStep(pkg.Name, 0, "")
	return state
}

// chatPackageStep is the set-up step for the package name, its digest
// binding the confirmation to that package.
func chatPackageStep(name string, size int64, sum string) modelHostBundledArchive {
	approval := "Set up chat with the engine package " + name + "."
	digest := sha256.Sum256([]byte(approval))
	return modelHostBundledArchive{Available: true, Name: name, Size: size, SHA256: sum,
		Approval: approval, ApprovalDigest: hex.EncodeToString(digest[:])}
}

// chatPackageApproval is the step digest for the chat package as it stands.
func (p *servicePanel) chatPackageApproval(ctx context.Context) string {
	return p.chatEngineState(ctx).Bundled.ApprovalDigest
}
