package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// replacedHostBinding is a host binding a registration edit replaced while
// permits on it may still wait to be carried. File is the declaration that
// served under it, as the host view read it; its binding is Binding. Refused
// records a replacement the carry check refused when it happened: its permits
// never move.
type replacedHostBinding struct {
	Binding string       `json:"binding"`
	File    providerFile `json:"file"`
	Refused bool         `json:"refused,omitempty"`
}

// replacedHostBindingsPerName bounds the bindings one host name keeps.
const replacedHostBindingsPerName = 4

// hostFilesSnapshot is, per program key, the serving host declaration of each
// host name as the host view reads it from this state. A legacy record that
// keeps its facets in separate files is left out.
func (s *applicationV3Registrations) hostFilesSnapshot(ctx context.Context) map[string]map[string]providerFile {
	out := make(map[string]map[string]providerFile, len(s.programs))
	for key := range s.programs {
		if _, opaque := s.legacyPrograms[key]; opaque {
			continue
		}
		files, err := s.projectProgramProviders(ctx, key)
		if err != nil {
			continue
		}
		hosts := map[string]providerFile{}
		for name, file := range selectedHostFiles(files) {
			if hostRightsDeclaration(file) {
				hosts[name] = file
			}
		}
		if len(hosts) != 0 {
			out[key] = hosts
		}
	}
	return out
}

// recordReplacedHostBindings stages, before a write, every host binding the
// write replaces: the binding read from disk for a name the same program still
// declares under another binding. A name or program that is gone takes its
// recorded bindings with it. restore undoes the staging after a failed write.
func (s *applicationV3Registrations) recordReplacedHostBindings(ctx context.Context) (restore func()) {
	prior := s.programHostBindingsReplaced
	current := s.hostFilesSnapshot(ctx)
	next := map[string]map[string][]replacedHostBinding{}
	for key, hosts := range current {
		for name, file := range hosts {
			kept := slices.Clone(prior[key][name])
			if old, ok := s.persistedHostFiles[key][name]; ok {
				if from, to := old.bindingID(), file.bindingID(); from != to && !slices.ContainsFunc(kept, func(r replacedHostBinding) bool { return r.Binding == from }) {
					kept = appendReplacedHost(kept, replacedHostBinding{Binding: from, File: old, Refused: !s.replacedHostCarries(key, old, file)})
				}
			}
			kept = slices.DeleteFunc(kept, func(r replacedHostBinding) bool { return r.Binding == file.bindingID() })
			if len(kept) > replacedHostBindingsPerName {
				kept = kept[len(kept)-replacedHostBindingsPerName:]
			}
			if len(kept) == 0 {
				continue
			}
			if next[key] == nil {
				next[key] = map[string][]replacedHostBinding{}
			}
			next[key][name] = kept
		}
	}
	s.programHostBindingsReplaced = next
	return func() { s.programHostBindingsReplaced = prior }
}

// appendReplacedHost adds the binding a write replaced. A refused
// replacement refuses every earlier binding of the name too: their permits
// reach the current binding only through the refused step.
func appendReplacedHost(kept []replacedHostBinding, r replacedHostBinding) []replacedHostBinding {
	if r.Refused {
		for i := range kept {
			kept[i].Refused = true
		}
	}
	return append(kept, r)
}

// replacedHostCarries is the carry check at the moment a write replaces old
// with now for program key: the same declarer, and either the same program
// (sameProgramStanding) or a package of the same maker with product standing
// after the update (takeoverMaker), as an update in its administrator-only
// folder.
func (s *applicationV3Registrations) replacedHostCarries(key string, old, now providerFile) bool {
	prior, before := s.persistedSources[key]
	image, after := s.programSources[key]
	if !before || !after || old.DeclaredBy != now.DeclaredBy || s.persistedDeclarers[key] != s.programDeclarers[key] {
		return false
	}
	if sameProgramStanding(prior, &image) {
		return true
	}
	return s.hostStanding != nil && s.hostStanding(now) && takeoverMaker(prior, takeover{file: now, image: image}) == ""
}

// validReplacedHostBindings keeps the recorded bindings a record may hold.
func validReplacedHostBindings(in map[string][]replacedHostBinding) map[string][]replacedHostBinding {
	out := map[string][]replacedHostBinding{}
	for name, list := range in {
		var kept []replacedHostBinding
		for _, r := range list {
			if name == "" || len(name) > 256 || r.File.Declaration.Name != name || !strings.HasPrefix(r.Binding, providerBindingPrefix) || len(r.Binding) > 128 {
				slog.Warn("registry: a replaced host binding was dropped: it names no provider binding of its host")
				continue
			}
			if r.Binding != r.File.bindingID() {
				slog.Warn("registry: a replaced host binding was dropped: its declaration has another binding")
				continue
			}
			kept = append(kept, r)
		}
		if len(kept) > replacedHostBindingsPerName {
			kept = kept[len(kept)-replacedHostBindingsPerName:]
		}
		if len(kept) != 0 {
			out[name] = kept
		}
	}
	return out
}

// replacedHostCarry is one recorded binding whose permits moved.
type replacedHostCarry struct {
	key, name, binding string
}

// carryReplacedHosts moves the person's permits from the host bindings a
// registration replaced to the binding that serves the same name for the same
// program now. A replacement refused when it happened never carries. The
// others carry where keepsBoundHostPermits admits the move, with the standing
// of the serving host read anew. It answers the records whose permits moved,
// which the caller clears, and every name an unrefused record holds for its
// serving program. A refused record moves nothing.
func (p *runtimeProviders) carryReplacedHosts(ctx context.Context, view hostBindingView) ([]replacedHostCarry, map[string]bool, error) {
	replaced, err := p.replacedHostBindings(ctx)
	if err != nil || len(replaced) == 0 {
		return nil, nil, err
	}
	var carried []replacedHostCarry
	held := map[string]bool{}
	var problems []error
	for _, name := range slices.Sorted(maps.Keys(view)) {
		host := view[name]
		if !host.serving || host.damaged || host.binding == "" {
			continue
		}
		for key, names := range replaced {
			if !identity.SameSubjectProgram(key, host.program) {
				continue
			}
			for _, r := range names[name] {
				file := r.File
				if !r.Refused && identity.SameSubjectProgram(file.Declaration.Program, host.program) {
					held[name] = true
				}
				if r.Refused || !identity.SameSubjectProgram(file.Declaration.Program, host.program) || r.Binding == host.binding {
					continue
				}
				before := hostBindingDeclaration{binding: r.Binding, program: file.Declaration.Program, declarer: file.DeclaredBy, product: host.product}
				if !keepsBoundHostPermits(before, host) {
					continue
				}
				moved, err := p.hostBindings.rights.policy.RebindHost(ctx, name, r.Binding, host.binding)
				if err != nil {
					problems = append(problems, fmt.Errorf("host permissions for %s: the permits of its replaced registration: %w", name, err))
					continue
				}
				if moved > 0 {
					p.report(fmt.Errorf("host permissions for %s: %d permits followed its updated registration", name, moved))
				}
				carried = append(carried, replacedHostCarry{key: key, name: name, binding: r.Binding})
			}
		}
	}
	return carried, held, errors.Join(problems...)
}

// replacedHostBindings reads the recorded replaced bindings of every program.
func (p *runtimeProviders) replacedHostBindings(ctx context.Context) (map[string]map[string][]replacedHostBinding, error) {
	if p.registrationDirectory == nil {
		return nil, nil
	}
	d := p.registrationDirectory()
	if d == nil {
		return nil, nil
	}
	if !d.lock(ctx) {
		return nil, errors.New("host permissions: the registry was not read for replaced host registrations")
	}
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return nil, nil
	}
	out := make(map[string]map[string][]replacedHostBinding, len(d.v3.programHostBindingsReplaced))
	for key, names := range d.v3.programHostBindingsReplaced {
		out[key] = maps.Clone(names)
	}
	return out, nil
}

// clearReplacedHosts removes the carried records from the registry.
func (p *runtimeProviders) clearReplacedHosts(ctx context.Context, carried []replacedHostCarry) error {
	if len(carried) == 0 || p.registrationDirectory == nil {
		return nil
	}
	d := p.registrationDirectory()
	if d == nil || !d.lock(ctx) {
		return errors.New("host permissions: the registry was not open to clear carried host registrations")
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil
	}
	// The clear changes only the record of replaced bindings, so the binding
	// view stays published.
	return d.withRegistrationStorageLocked(keepHostBindings(ctx), func(map[string]legacy.ApplicationDescriptor) error {
		changed := false
		all := maps.Clone(d.v3.programHostBindingsReplaced)
		for _, c := range carried {
			for key := range all {
				if identity.SameSubjectProgram(key, c.key) {
					c.key = key
				}
			}
			list := all[c.key][c.name]
			rest := slices.DeleteFunc(slices.Clone(list), func(r replacedHostBinding) bool { return r.Binding == c.binding })
			if len(rest) == len(list) {
				continue
			}
			changed = true
			names := maps.Clone(all[c.key])
			if len(rest) == 0 {
				delete(names, c.name)
			} else {
				names[c.name] = rest
			}
			if len(names) == 0 {
				delete(all, c.key)
			} else {
				all[c.key] = names
			}
		}
		if !changed {
			return nil
		}
		d.v3.programHostBindingsReplaced = all
		return d.v3.persistLocked(ctx, maps.Clone(d.v3.entries))
	})
}

// trimOldestReplacedHost drops the oldest recorded binding of the host name
// with the most of them. It reports false when none is left.
func trimOldestReplacedHost(names map[string][]replacedHostBinding) bool {
	longest := ""
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if len(names[name]) > len(names[longest]) {
			longest = name
		}
	}
	if len(names[longest]) == 0 {
		return false
	}
	if rest := names[longest][1:]; len(rest) == 0 {
		delete(names, longest)
	} else {
		names[longest] = rest
	}
	return true
}
