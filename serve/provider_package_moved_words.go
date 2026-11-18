package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// packageWordRow is one row of moved_options.json's package_words: a word an
// earlier line of the provider facet From carried for what the engine package
// facet Facet now serves. The words of one facet move together, when the
// line holds the word of the row that names a Modality: that word's value is
// the model the facet then lists. A Copy word goes along and also stays on
// the earlier line. A line that holds Unless (a word=value) moves nothing to
// Facet.
type packageWordRow struct {
	Word     string `json:"word"`
	From     string `json:"from"`
	Facet    string `json:"facet"`
	Modality string `json:"modality,omitempty"`
	Copy     bool   `json:"copy,omitempty"`
	Unless   string `json:"unless,omitempty"`
}

// packageWordGroup is the words of one line that go to one facet.
type packageWordGroup struct {
	model, modality string
	moved, copied   []string
	left            []string
}

// packageWordsOf reads line by the rows of facet. It is false when the line
// holds no row's model word, holds the facet's Unless, or holds a valued
// row word with no value.
func packageWordsOf(rows []packageWordRow, facet string, line []string) (packageWordGroup, bool) {
	var g packageWordGroup
	row := func(word string) (packageWordRow, bool) {
		for _, r := range rows {
			if r.Facet == facet && r.Word == word {
				return r, true
			}
		}
		return packageWordRow{}, false
	}
	for _, r := range rows {
		if r.Facet != facet || r.Unless == "" {
			continue
		}
		word, value, _ := strings.Cut(r.Unless, "=")
		for i, a := range line {
			if a == r.Unless || a == word && i+1 < len(line) && line[i+1] == value {
				return g, false
			}
		}
	}
	for i := 0; i < len(line); i++ {
		word, value, inline := line[i], "", false
		if w, v, ok := strings.Cut(word, "="); ok && strings.HasPrefix(w, "--") {
			word, value, inline = w, v, true
		}
		r, ok := row(word)
		if !ok {
			g.left = append(g.left, line[i])
			continue
		}
		pair := []string{line[i]}
		if !inline {
			if i+1 >= len(line) {
				return g, false
			}
			value = line[i+1]
			pair = append(pair, value)
			i++
		}
		if r.Modality != "" {
			g.model, g.modality = value, r.Modality
		}
		if r.Copy {
			g.copied = append(g.copied, pair...)
			g.left = append(g.left, pair...)
		} else {
			g.moved = append(g.moved, pair...)
		}
	}
	return g, g.model != ""
}

// holdsWord reports whether line holds word, alone or as word=value.
func holdsWord(line []string, word string) bool {
	return slices.ContainsFunc(line, func(a string) bool { return a == word || strings.HasPrefix(a, word+"=") })
}

// movePackageWords moves the words package_words lists from the line of any
// other provider facet to the facet the table names that an installed engine
// package's registration holds: the earlier line's video set reaches the
// package that serves it, whichever package arrived first. Both records
// change in one registry write. A line whose words cannot move keeps them,
// with one log line. The person's rules on the earlier provider carry to the package
// facet first. It reports whether a registration changed.
func (p *runtimeProviders) movePackageWords(ctx context.Context) bool {
	if p.registrationDirectory == nil || p.installation == "" || len(moved.PackageWords) == 0 {
		return false
	}
	d := p.registrationDirectory()
	if d == nil {
		return false
	}
	targets := map[string]string{} // facet name -> package program
	packages := map[string]providerFile{}
	for _, pkg := range p.packageDeclarationsWithStanding() {
		if slices.ContainsFunc(moved.PackageWords, func(r packageWordRow) bool { return r.Facet == pkg.Declaration.Name }) {
			targets[pkg.Declaration.Name] = identity.NormalizeSubjectProgram(pkg.Declaration.Program)
			packages[pkg.Declaration.Name] = pkg
		}
	}
	if len(targets) == 0 {
		return false
	}
	type move struct {
		from, to, fromFacet, toFacet string
		takenOver                    bool
	}
	var lines, distrusted []string
	var carried []move
	plan := func(s *applicationV3Registrations, entries map[string]applicationV3Registration) ([]move, error) {
		var out []move
		for name, program := range targets {
			target, ok := s.programRecord(program)
			if !ok || !registrationHasFacet(target.Spec, registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}) {
				continue
			}
			keys := slices.Sorted(maps.Keys(s.programs))
			keys = append(keys, slices.Sorted(maps.Keys(s.legacyPrograms))...)
			for _, key := range keys {
				if key == program {
					continue
				}
				spec, err := s.programSpec(ctx, key, entries)
				if err != nil {
					return nil, err
				}
				for _, f := range spec.Providers {
					if !slices.ContainsFunc(moved.PackageWords, func(r packageWordRow) bool { return r.Facet == name && r.From == f.Name }) {
						continue
					}
					if _, ok := packageWordsOf(moved.PackageWords, name, f.Arguments); !ok {
						continue
					}
					if why := p.packageWordSource(s, key, spec.Program, f.Name, program, packages[name]); why != "" {
						distrusted = append(distrusted, fmt.Sprintf("engine packages: the %s words of %s at %s stay on its line: %s", name, f.Name, spec.Program, why))
						continue
					}
					out = append(out, move{from: key, to: program, fromFacet: f.Name, toFacet: name, takenOver: p.packageStanding(spec.Program, f.Name)})
				}
			}
		}
		return out, nil
	}
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		lines, carried, distrusted = lines[:0], carried[:0], distrusted[:0]
		moves, err := plan(s, entries)
		if err != nil {
			return registration.Change{}, err
		}
		cloned := false
		for _, m := range moves {
			why, err := applyPackageWords(ctx, s, entries, m.from, m.fromFacet, m.to, m.toFacet, m.takenOver, &cloned)
			if err != nil {
				return registration.Change{}, err
			}
			if why != "" {
				lines = append(lines, fmt.Sprintf("engine packages: the %s words of %s stay on its line: %s", m.toFacet, m.fromFacet, why))
				continue
			}
			lines = append(lines, fmt.Sprintf("engine packages: the %s words of %s moved to the package's %s", m.toFacet, m.fromFacet, m.toFacet))
			carried = append(carried, m)
		}
		if len(carried) == 0 {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "kept"}, nil
		}
		// The rules carry before the words move; a carry is safe to repeat.
		for _, m := range carried {
			// The person's rules on the program whose line gave the words
			// hold for the package's program too; the source keeps its own.
			if p.takeoverRules != nil {
				// The rules arrive pinned to the package program's
				// registered image, checked again at the write.
				source, ok := s.programSources[m.to]
				if !ok {
					return registration.Change{}, fmt.Errorf("the rules of %s did not carry to %s: its image record is not there", m.from, m.to)
				}
				if err := p.takeoverRules(withCheckedImage(ctx, source), m.from, m.to, true); err != nil {
					return registration.Change{}, fmt.Errorf("the rules of %s did not carry to %s: %w", m.from, m.to, err)
				}
			}
			if err := p.carryPackageWordRules(ctx, m.fromFacet, m.toFacet); err != nil {
				return registration.Change{}, fmt.Errorf("the rules on %s did not carry to %s: %w", m.fromFacet, m.toFacet, err)
			}
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	for _, line := range append(distrusted, lines...) {
		p.report(errors.New(line))
	}
	if out.Outcome == registration.OutcomeUnavailable {
		p.report(fmt.Errorf("engine packages: no words moved: %s", out.Reason))
	}
	return out.Outcome == registration.OutcomeApplied
}

// packageWordSource is why the record key, at program, may not give its
// words to the package facet at target; "" when it may. A source is the
// product's own: the registration of an installed engine package that
// declares the facet, or of a removed program in the installation's tools
// tree. Either way its recorded maker must be the package program's, as the
// takeover reads it: standing alone moves no word and no rule to another
// maker's program.
func (p *runtimeProviders) packageWordSource(s *applicationV3Registrations, key, program, facet, target string, pkg providerFile) string {
	if !p.packageStanding(program, facet) {
		if !inToolsTree(program, filepath.Dir(p.installation)) {
			return "it is no registration of the installation or of an engine package"
		}
		if _, err := os.Lstat(program); !errors.Is(err, fs.ErrNotExist) {
			return "its program is still installed and is no engine package's"
		}
	}
	recorded, ok := s.programSources[key]
	if !ok {
		return "its image record cannot be read"
	}
	image, ok := s.programSources[target]
	if !ok {
		return "the package's image record cannot be read"
	}
	if why := takeoverMaker(recorded, takeover{file: pkg, image: image}); why != "" {
		return why
	}
	return ""
}

// applyPackageWords moves one line's words inside a registry edit. It
// returns why they stay, "" when they moved.
func applyPackageWords(ctx context.Context, s *applicationV3Registrations, entries map[string]applicationV3Registration, from, fromFacet, to, toFacet string, takenOver bool, cloned *bool) (string, error) {
	source, err := s.programSpec(ctx, from, entries)
	if err != nil {
		return "", err
	}
	target, err := s.programSpec(ctx, to, entries)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(source.Providers, func(f registration.ProviderFacet) bool { return f.Name == fromFacet })
	j := slices.IndexFunc(target.Providers, func(f registration.ProviderFacet) bool { return f.Name == toFacet })
	if i < 0 || j < 0 {
		return "the facet is gone", nil
	}
	g, ok := packageWordsOf(moved.PackageWords, toFacet, source.Providers[i].Arguments)
	if !ok {
		return "they no longer read whole", nil
	}
	have := target.Providers[j]
	switch {
	case slices.ContainsFunc(have.Models, func(m registration.ScopedModel) bool { return m.Modality == g.modality }):
		return toFacet + " already serves a " + g.modality + " model", nil
	case !servesModality(have, g.modality):
		return toFacet + " does not serve " + g.modality, nil
	}
	next := have
	next.Arguments = slices.Clone(have.Arguments)
	for k := 0; k < len(g.copied); {
		n := 1
		if !strings.Contains(g.copied[k], "=") && k+1 < len(g.copied) {
			n = 2
		}
		if !holdsWord(next.Arguments, strings.SplitN(g.copied[k], "=", 2)[0]) || g.copied[k] == "--runtime-program" {
			next.Arguments = append(next.Arguments, g.copied[k:k+n]...)
		}
		k += n
	}
	next.Arguments = append(next.Arguments, g.moved...)
	model := registration.ScopedModel{Modality: g.modality, Model: g.model}
	next.Models = append(slices.Clone(have.Models), model)
	old := source.Providers[i]
	old.Arguments = g.left
	if takenOver {
		// A package's own line keeps a copied word only until the words
		// it was kept for have moved.
		var dropped []string
		old.Arguments, dropped = splitServeWords(g.left, takeoverDrops)
		var unmoved []string
		for k := 0; k < len(dropped); k++ {
			name := strings.SplitN(dropped[k], "=", 2)[0]
			value := !strings.Contains(dropped[k], "=") && k+1 < len(dropped) && !strings.HasPrefix(dropped[k+1], "--")
			if !slices.Contains(g.copied, name) {
				unmoved = append(unmoved, dropped[k])
				if value {
					unmoved = append(unmoved, dropped[k+1])
				}
			}
			if value {
				k++
			}
		}
		if len(unmoved) > 0 {
			takeoverWarning("providers: " + old.Name + ": the package's line leaves out " + strings.Join(unmoved, " ") + ": the package serves its own engine, memory and state")
		}
	}
	old.Models = slices.DeleteFunc(slices.Clone(old.Models), func(m registration.ScopedModel) bool { return m == model })

	if !*cloned {
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		*cloned = true
	}
	for _, c := range []struct {
		key   string
		spec  registration.RegistrationSpec
		facet registration.ProviderFacet
	}{{to, target, next}, {from, source, old}} {
		record, ok := s.programRecord(c.key)
		if !ok {
			return "a registration is gone", nil
		}
		revision, err := applicationToken()
		if err != nil {
			return "", err
		}
		if approval, ok := s.programApprovals[c.key]; ok && approval.Revision == record.Revision {
			approval.Revision = revision
			s.programApprovals[c.key] = approval
		}
		record.Revision = revision
		spec := c.spec
		spec.Providers = slices.Clone(spec.Providers)
		at := slices.IndexFunc(spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == c.facet.Name })
		spec.Providers[at] = c.facet
		s.keepProgramShape(c.key, record, spec)
	}
	return "", nil
}

// carryPackageWordRules carries every rule on the earlier provider to the
// package facet that now serves its words. Nil rights carry nothing.
func (p *runtimeProviders) carryPackageWordRules(ctx context.Context, from, to string) error {
	if p.packageWordRules == nil {
		return nil
	}
	return p.packageWordRules(ctx, from, to)
}

// carryHostRules carries each rule whose resource is the provider from to
// the provider to, as rights.CarryRules does: the source rules stay, and a
// rule on to stands unless a later Block replaces it.
func (r *runtimeRights) carryHostRules(ctx context.Context, from, to string) error {
	if r == nil || r.policy == nil {
		return errors.New("rights are not running")
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		return err
	}
	source, target := inference.ResourceHost(from), inference.ResourceHost(to)
	var carries []rights.RuleCarry
	for _, rule := range snapshot.Rules {
		if rule.Resource != source {
			continue
		}
		carries = append(carries, rights.RuleCarry{Subject: rule.Subject, Action: rule.Action, To: target, Blocks: []string{source}, Permits: []string{source}})
	}
	if len(carries) == 0 {
		return nil
	}
	r.kept()
	written, err := r.policy.CarryRules(ctx, carries, rights.RuleEdit{By: r.self(), Why: enginePackageTakeoverWhy}, ctx.Err)
	if err != nil {
		return err
	}
	slog.Info("engine packages: rules on a provider carried to the package that serves its words", "from", from, "to", to, "carried", len(written))
	return nil
}
