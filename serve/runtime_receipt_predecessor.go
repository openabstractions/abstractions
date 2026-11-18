package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	cas "github.com/openabstractions/abstraction-cas/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func adoptionPathAbsent(ctx context.Context, path string) bool {
	if err := oasetup.ResetSafePath(ctx, path); err != nil {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func noSavedDirectoryEntries(ctx context.Context, path string) bool {
	if err := oasetup.ResetSafePath(ctx, path); err != nil {
		return false
	}
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !before.IsDir() {
		return false
	}
	dir, err := os.Open(path)
	if err != nil {
		return false
	}
	defer dir.Close()
	if held, err := dir.Stat(); err != nil || !os.SameFile(before, held) {
		return false
	}
	entries, err := dir.ReadDir(1)
	if !errors.Is(err, io.EOF) || len(entries) != 0 {
		return false
	}
	after, err := os.Lstat(path)
	return err == nil && os.SameFile(before, after)
}

func noPriorProviderState(ctx context.Context, state, registry string) bool {
	return adoptionPathAbsent(ctx, filepath.Join(state, oasetup.DisabledDeclarationsFile)) &&
		noSavedDirectoryEntries(ctx, filepath.Join(state, providersDir)) &&
		noSavedDirectoryEntries(ctx, registry) && noSavedDirectoryEntries(ctx, setAsideFolder(registry))
}

// The 0.8.0 and 0.8.1 Windows installers shipped the receipt features'
// declarations, by provider and program. Seeing each in the saved index
// distinguishes completed adoption of the bundled inputs from an older
// start that wrote grants before it saved them. Never read the successor
// installation's declaration folder for this proof.
var publishedProviderSources = func() map[string]string {
	out := map[string]string{}
	for _, f := range product.ReceiptFeatures() {
		out[f.Provider] = f.Program
	}
	return out
}()

type predecessorProviderRoster struct {
	tools     string
	installed map[string]bool
}

func (r *predecessorProviderRoster) anyInstalled() bool {
	for _, installed := range r.installed {
		if installed {
			return true
		}
	}
	return false
}

// priorAutomaticPermissionTargets reads a complete supported predecessor
// snapshot before the runtime attaches, repairs or adopts its registry.
// With unmanaged legacy declarations, quarantined records or mixed payloads,
// the index cannot prove a complete old set and the legacy writers stay held.
func (s *applicationV3Registrations) priorAutomaticPermissionTargets(ctx context.Context, state string, roster *predecessorProviderRoster) ([]appliedRule, bool) {
	if runtime.GOOS != "windows" || !noSavedDirectoryEntries(ctx, filepath.Join(state, providersDir)) || !noSavedDirectoryEntries(ctx, setAsideFolder(s.dir)) {
		return nil, false
	}
	path := filepath.Join(s.dir, "index.json")
	first, err := cas.ReadLimitContext(ctx, path, applicationV3IndexLimit)
	var index registrationProgramIndex
	if err != nil {
		return nil, false
	}
	if first == nil {
		return nil, roster != nil && !roster.anyInstalled() && noSavedDirectoryEntries(ctx, s.dir)
	}
	if registrationStrict(first, &index) != nil || index.Version != 1 || len(index.Prepared) != 0 {
		return nil, false
	}
	if _, err := s.readProgramIndex(ctx, first); err != nil {
		return nil, false
	}
	for _, ref := range index.Programs {
		data, err := s.readProgramFile(ctx, ref)
		if err != nil || !publishedProviderPayload(data) {
			return nil, false
		}
	}
	disabledPath := filepath.Join(state, oasetup.DisabledDeclarationsFile)
	mask, err := cas.ReadLimitContext(ctx, disabledPath, registrationRecordFileLimit)
	var disabled []string
	if err != nil || mask != nil && (json.Unmarshal(mask, &disabled) != nil || disabled == nil || len(disabled) > maxProviders) {
		return nil, false
	}
	for _, name := range disabled {
		if !providerName.MatchString(name) {
			return nil, false
		}
	}
	targets, known := s.publishedProviderTargets(disabled, roster)
	if !known {
		return nil, false
	}
	lastMask, maskErr := cas.ReadLimitContext(ctx, disabledPath, registrationRecordFileLimit)
	lastIndex, indexErr := cas.ReadLimitContext(ctx, path, applicationV3IndexLimit)
	if maskErr != nil || indexErr != nil || !bytes.Equal(mask, lastMask) || !bytes.Equal(first, lastIndex) ||
		!noSavedDirectoryEntries(ctx, filepath.Join(state, providersDir)) || !noSavedDirectoryEntries(ctx, setAsideFolder(s.dir)) {
		return nil, false
	}
	return targets, true
}

func publishedProviderPayload(data []byte) bool {
	var raw struct {
		Image struct {
			Code json.RawMessage `json:"code"`
		} `json:"image"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return false
	}
	// These are exactly the identity.Code fields in both releases. A new
	// observation writes additional publisher fields even when they are
	// empty. Retained members are inspected before that read projection.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw.Image.Code, &fields) != nil || len(fields) != 11 {
		return false
	}
	for _, field := range [...]string{"Subject", "Issuer", "Trusted", "Status", "Catalog", "Description", "OriginalName", "TeamID", "SharedInterpreter", "RunsForeignCode", "ForeignCode"} {
		if fields[field] == nil {
			return false
		}
	}
	return true
}

func (s *applicationV3Registrations) publishedProviderTargets(disabled []string, roster *predecessorProviderRoster) ([]appliedRule, bool) {
	if len(s.legacyPrograms) != 0 {
		return nil, false
	}
	seen := map[string]bool{}
	var targets []appliedRule
	for key, record := range s.programs {
		if s.programApprovals[key].Pending {
			return nil, false
		}
		for _, facet := range record.Spec.Providers {
			if seen[facet.Name] {
				return nil, false
			}
			seen[facet.Name] = true
			ref := registration.FacetReference{Kind: registration.FacetKindProvider, Name: facet.Name}
			source := registrationFacetSourceOf(s, key, ref)
			if expected, bundled := publishedProviderSources[facet.Name]; bundled {
				if source != registration.SourceInstallation || !identity.SamePathName(filepath.Base(record.Spec.Program), expected) || s.programFacetDigests[key][ref] == "" {
					return nil, false
				}
				if roster != nil && (!roster.installed[facet.Name] || !identity.SamePathName(filepath.Dir(record.Spec.Program), roster.tools)) {
					return nil, false
				}
			} else if source == registration.SourceInstallation {
				return nil, false
			}
			condition := registrationConditionOf(s, key, ref)
			if condition.Pending {
				return nil, false
			}
			masked := registrationSourceWord(source) != declarationSourceOperator && slices.Contains(disabled, facet.Name)
			if condition.Disabled || record.State != registration.StateEnabled || masked {
				continue
			}
			declared := providerDeclaration{Program: record.Spec.Program, Resources: facet.Resources}
			for _, file := range s.programCompatibility[key] {
				if file.Declaration.Name == facet.Name && !file.Declaration.host() && !file.Declaration.remote() {
					declared = file.Declaration
					break
				}
			}
			if declared.Program != record.Spec.Program {
				return nil, false
			}
			for _, name := range declared.resources("store") {
				targets = append(targets, appliedRule{declared.Program, ActionInventoryProvide, ResourceStore(name)})
			}
			cards := declared.resources("card")
			if len(cards) != 0 {
				targets = append(targets, appliedRule{declared.Program, resourceservice.ActionHold, resourceservice.ResourceAwake})
			}
			for _, name := range cards {
				targets = append(targets, appliedRule{declared.Program, resourceservice.ActionHold, ResourceCard(name)})
			}
		}
	}
	for name := range publishedProviderSources {
		if (roster == nil || roster.installed[name]) && !seen[name] {
			return nil, false
		}
	}
	return targets, true
}
