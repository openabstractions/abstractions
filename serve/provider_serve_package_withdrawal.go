package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// servePackageLine is one registered provider facet whose line serves an
// engine package folder through a host program.
type servePackageLine struct {
	key, name, program, folder string
}

// withdrawServePackageLines withdraws each registered provider facet whose
// first argument is serve-package and whose program, directly in the
// installation's tools folder, is absent. Such a
// line names a host program that left the installation; its package folder
// stays on disk. A program whose presence cannot be read, and any line while
// a Windows Installer transaction may still be replacing files, stays until
// a later pass. Each withdrawal writes one log line naming the declaration
// and its folder. It reports whether a facet was withdrawn.
func (p *runtimeProviders) withdrawServePackageLines(ctx context.Context, d *applicationDirectory) bool {
	canonical, _, _, err := d.programProviderSnapshot(ctx)
	if err != nil {
		p.report(fmt.Errorf("serve-package lines: the registry cannot be read; nothing is withdrawn: %w", err))
		return false
	}
	var lines []servePackageLine
	for _, held := range canonical {
		decl := held.Declaration
		if held.RegistrationKey == "" || len(decl.Arguments) == 0 || decl.Arguments[0] != servePackageCommand {
			continue
		}
		// Only 0.9.0's model host lay directly in the installation's tools
		// folder. A package root's own line keeps its models and Keep while
		// its program is missing for a moment or its drive is away.
		if decl.Program == "" || p.installation == "" || !product.InFolder(decl.Program, filepath.Dir(p.installation)) {
			continue
		}
		if _, err := os.Lstat(decl.Program); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				p.report(fmt.Errorf("serve-package line %s stays: its program %s cannot be read: %w", decl.Name, decl.Program, err))
			}
			continue
		}
		lines = append(lines, servePackageLine{key: held.RegistrationKey, name: decl.Name, program: decl.Program, folder: decl.packageFolder()})
	}
	if len(lines) == 0 {
		return false
	}
	if !installerSettled(ctx) {
		p.report(errors.New("serve-package lines stay until the running installer transaction ends"))
		return false
	}
	var withdrawn []servePackageLine
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		withdrawn = withdrawn[:0]
		cloned := false
		for _, line := range lines {
			record, ok := s.programRecord(line.key)
			if !ok {
				continue
			}
			spec, err := s.programSpec(ctx, line.key, entries)
			if err != nil {
				return registration.Change{}, err
			}
			facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: line.name}
			if !registrationHasFacet(spec, facet) {
				continue
			}
			if !cloned {
				s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
				cloned = true
			}
			if err := dropRegistrationFacet(s, line.key, record, spec, facet); err != nil {
				return registration.Change{}, err
			}
			withdrawn = append(withdrawn, line)
		}
		if len(withdrawn) == 0 {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "none"}, nil
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		if out.Outcome == registration.OutcomeUnavailable {
			p.report(fmt.Errorf("serve-package lines: nothing was withdrawn: %s", out.Reason))
		}
		return false
	}
	for _, line := range withdrawn {
		p.report(fmt.Errorf("serve-package line %s withdrawn: its program %s is gone; its folder %s stays", line.name, line.program, line.folder))
	}
	return true
}

// installerSettled reports that no Windows Installer transaction is running
// now, read as integration removal reads it. A running or unreadable
// transaction is "not known yet".
func installerSettled(ctx context.Context) bool {
	check, cancel := context.WithCancel(ctx)
	defer cancel()
	decision := integrationRemovalCheck(check)
	return decision.remove && decision.wait == nil
}
