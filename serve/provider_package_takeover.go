package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Takeover by name. An engine package that declares a name the person's
// registry holds for a program the installation no longer has takes over
// that registration: the facet moves to the package's program with its
// Keep, its turned-off state, its condition and its generation. The new
// facet is the package declaration's facet with the old facet's arguments
// after the package's own, less the leading arguments the package's line
// repeats, so every word the person chose stays. The config keys the
// package's declaration names keep their designations, and the launch of a
// kept registration grants their reads again.
//
// The takeover runs only for the same maker: the package program's signer
// equals the signer the old registration's image record holds, or both are
// unsigned and the package program passes the administrator-only check.
// Another maker's package takes nothing over and waits for the person's
// Keep while the old registration holds the name. Every rule of the old
// program moves to the package's program, and other subjects' rules on the
// old program's path follow to the new path, in one rights edit before the
// registry edit; when that edit fails the registration stays until the
// next pass.
//
// The old program must lie inside the running installation's tools tree,
// which holds the package roots and the runtime itself, and must be gone.
// An old program that exists, or that cannot be read, keeps its
// registration, as does one outside the tools tree and one
// that registers applications. A waiting Keep ends: installing the package
// is the consent it asked for. Each registration that stays is
// logged. A registry that cannot be read takes nothing over. Applying the
// takeover again finds nothing left to move.

// takeover is one facet that moves from the registration of a gone program
// to an installed package's program.
type takeover struct {
	key   string
	facet registration.FacetReference
	file  providerFile
	image applicationV3Source
	// spec and digest are the package declaration's facet as adoption
	// records it, input its input digest.
	spec   registration.RegistrationSpec
	digest string
	input  string
	held   func() error
	// old is the program whose registration the package takes over.
	old string
	// binding is the host binding the old registration's facet had, empty
	// when the facet was no host.
	binding string
	// operator reports whether a declarer is one of the runtime's operator
	// programs; nil admits none.
	operator func(program string) bool
}

// takePackageNamesOver applies the takeover to the registry. It reports
// whether a registration moved.
func (p *runtimeProviders) takePackageNamesOver(ctx context.Context) bool {
	if p.registrationDirectory == nil || p.installation == "" {
		return false
	}
	d := p.registrationDirectory()
	if d == nil {
		return false
	}
	p.withdrawServePackageLines(ctx, d)
	packages := p.packageDeclarationsWithStanding()
	if len(packages) == 0 {
		return false
	}
	canonical, _, _, err := d.programProviderSnapshot(ctx)
	if err != nil {
		p.report(fmt.Errorf("engine packages: the registry cannot be read; no registration is taken over: %w", err))
		return false
	}
	tools := filepath.Dir(p.installation)
	var candidates []takeover
	awaiting := map[string]string{}
	defer func() {
		p.awaitingMaker.Store(&awaiting)
		for _, c := range candidates {
			_ = c.release()
		}
	}()
	for _, pkg := range packages {
		name := pkg.Declaration.Name
		for _, held := range canonical {
			if held.Declaration.Name != name || held.RegistrationKey == "" || product.SameProgram(held.Declaration.Program, pkg.Declaration.Program) {
				continue
			}
			old := held.Declaration.Program
			if !inToolsTree(old, tools) {
				p.report(fmt.Errorf("engine package %s: %s stays registered to %s, which lies outside the installation's tools", filepath.Base(pkg.PackageRoot), name, old))
				continue
			}
			if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
				if err != nil {
					p.report(fmt.Errorf("engine package %s: %s stays registered to %s, which cannot be read: %w", filepath.Base(pkg.PackageRoot), name, old, err))
				} else {
					p.report(fmt.Errorf("engine package %s: %s stays registered to %s, which is still installed", filepath.Base(pkg.PackageRoot), name, old))
				}
				continue
			}
			c, err := p.prepareTakeover(ctx, held.RegistrationKey, pkg)
			if err != nil {
				p.report(fmt.Errorf("engine package %s: %s stays registered to %s: %w", filepath.Base(pkg.PackageRoot), name, old, err))
				continue
			}
			c.old = old
			c.binding = p.registeredHostBinding(ctx, name, old)
			candidates = append(candidates, c)
			recorded, found := d.programImageRecord(ctx, held.RegistrationKey)
			if !found {
				p.report(fmt.Errorf("engine package %s: %s stays registered to %s, whose image record cannot be read", filepath.Base(pkg.PackageRoot), name, old))
				candidates = candidates[:len(candidates)-1]
				_ = c.release()
				continue
			}
			if why := takeoverMaker(recorded, c); why != "" {
				awaiting[name] = pkg.Declaration.Program
				p.report(fmt.Errorf("engine package %s: %s stays registered to %s and the package waits for the person's Keep: %s", filepath.Base(pkg.PackageRoot), name, old, why))
				candidates = candidates[:len(candidates)-1]
				_ = c.release()
				continue
			}
		}
	}
	// The rules move first: a registration never moves without them. Each
	// package that takes a facet from an old program gets that program's
	// rules: a copy while the old registration keeps another provider facet,
	// the move with its last.
	sourceStays := takeoverSourcesStay(canonical, candidates)
	// A package program whose registration records that an earlier pass
	// moved this old program's rules to it takes the old program's Blocks
	// again, and other subjects' Blocks on the old program's path, and the
	// permits stay behind, so a permit the person deleted stays deleted.
	// The record is written in the registry edit after the rights edit: a
	// failure between them leaves no record, and the next pass moves every
	// rule again.
	kept := candidates[:0]
	failed := map[string]bool{}
	for i, c := range candidates {
		blocksOnly := d.programRulesTaken(ctx, identity.NormalizeSubjectProgram(c.file.Declaration.Program), c.old)
		if !sourceStays[i] && failed[c.key] {
			p.report(fmt.Errorf("engine package %s: %s stays registered to %s until the next pass: another package's copy of its rules failed", filepath.Base(c.file.PackageRoot), c.facet.Name, c.old))
			_ = c.release()
			continue
		}
		if err := p.moveTakenRules(withCheckedImage(ctx, c.image), c.old, identity.NormalizeSubjectProgram(c.file.Declaration.Program), sourceStays[i], blocksOnly); err != nil {
			p.report(fmt.Errorf("engine package %s: %s stays registered to %s until the next pass: its rules did not move: %w", filepath.Base(c.file.PackageRoot), c.facet.Name, c.old, err))
			failed[c.key] = true
			_ = c.release()
			continue
		}
		kept = append(kept, c)
	}
	candidates = kept
	if len(candidates) == 0 {
		return false
	}
	var moved, stays, questions []string
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		moved, stays, questions = moved[:0], stays[:0], questions[:0]
		cloned := false
		for _, c := range candidates {
			why, question, err := applyTakeover(ctx, s, entries, c, &cloned)
			if err != nil {
				return registration.Change{}, err
			}
			if why != "" {
				stays = append(stays, fmt.Sprintf("engine package %s: %s stays registered to %s: %s", filepath.Base(c.file.PackageRoot), c.facet.Name, c.key, why))
				continue
			}
			moved = append(moved, fmt.Sprintf("engine package %s took over %s from %s", filepath.Base(c.file.PackageRoot), c.facet.Name, c.key))
			if question != "" {
				questions = append(questions, question)
			}
		}
		if len(moved) == 0 {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "kept"}, nil
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome == registration.OutcomeUnavailable {
		p.report(fmt.Errorf("engine packages: no registration was taken over: %s", out.Reason))
		return false
	}
	lines := stays
	if out.Outcome == registration.OutcomeApplied {
		lines = append(slices.Clone(moved), stays...)
	}
	for _, line := range lines {
		p.report(errors.New(line))
	}
	if out.Outcome != registration.OutcomeApplied {
		return false
	}
	for _, question := range questions {
		d.withdrawKeepQuestion(ctx, question)
	}
	p.setAsideTakenDeclarations(candidates)
	return true
}

// packageDeclarationsWithStanding are the installed package declarations
// with product standing, each with the disabled state adoption reads.
func (p *runtimeProviders) packageDeclarationsWithStanding() []providerFile {
	disabled, _, err := p.disabledDeclarations()
	if err != nil {
		p.report(fmt.Errorf("engine packages: the turned-off names cannot be read; no registration is taken over: %w", err))
		return nil
	}
	var out []providerFile
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot == "" || !p.shippedProvider(f) {
			continue
		}
		f.Disabled = disabled[f.Declaration.Name]
		out = append(out, f)
	}
	return out
}

// prepareTakeover reads the package program's image and the facet adoption
// would record for the package's declaration.
func (p *runtimeProviders) prepareTakeover(ctx context.Context, key string, pkg providerFile) (takeover, error) {
	c := takeover{key: key, file: pkg, facet: registration.FacetReference{Kind: registration.FacetKindProvider, Name: pkg.Declaration.Name},
		operator: p.takeoverOperator()}
	if pkg.unbound != "" {
		return c, fmt.Errorf("the package's files differ from its manifest (%s)", pkg.unbound)
	}
	verification, reason, image, ours := observeRegistrationImageStanding(ctx, pkg.Declaration.Program, nil)
	if image == nil || verification != registration.VerificationVerified && verification != registration.VerificationUnverified {
		return c, fmt.Errorf("the package's program image cannot be read (%s)", reason)
	}
	if p.imageDecidesStanding(pkg) && !ours {
		// A root in the person's own folder takes a registration over only
		// on the image observed here: bound, trusted and ours.
		return c, errors.New("the package's program image is not signed by OpenAbstractions' signer")
	}
	held, pinned, err := pinFirstUnsignedRegistrationImage(ctx, *image)
	if err != nil {
		return c, fmt.Errorf("the package's program image cannot be pinned: %w", err)
	}
	if held != nil {
		c.held = held.Close
	}
	c.image = pinned
	c.image.Program = identity.NormalizeSubjectProgram(pinned.Program)
	spec, digest, err := declarationFacetDigest(pkg)
	if err != nil {
		return c, err
	}
	raw, err := registrationJSON(spec)
	if err != nil {
		return c, err
	}
	compatibility, _ := json.Marshal([]providerFile{pkg})
	c.spec, c.digest, c.input = spec, digest, applicationV3Hash(append(raw, compatibility...))
	return c, nil
}

// applyTakeover moves one facet inside a registry edit. It returns why the
// registration stays, "" when the facet moved, and the waiting Keep
// question the move ends.
func applyTakeover(ctx context.Context, s *applicationV3Registrations, entries map[string]applicationV3Registration, c takeover, cloned *bool) (string, string, error) {
	record, ok := s.programRecord(c.key)
	if !ok {
		return "it is no longer registered", "", nil
	}
	spec, err := s.programSpec(ctx, c.key, entries)
	if err != nil {
		return "", "", err
	}
	switch {
	case !registrationHasFacet(spec, c.facet):
		return "it no longer serves the name", "", nil
	case len(spec.Applications) > 0:
		return "it registers applications", "", nil
	}
	if why := takeoverMaker(s.programSources[c.key], c); why != "" {
		return why, "", nil
	}
	if record.State == registration.StatePendingApproval && !waitingKeepEnds(s, c, spec) {
		return "it waits for the person's Keep of a change no person's command made", "", nil
	}
	next := identity.NormalizeSubjectProgram(c.file.Declaration.Program)
	target, exists := s.programRecord(next)
	if exists {
		targetSpec, err := s.programSpec(ctx, next, entries)
		if err != nil {
			return "", "", err
		}
		switch {
		case registrationHasFacet(targetSpec, c.facet):
			return "the package's program already serves the name", "", nil
		case !packageOwnRegistration(s, next, c.file.PackageRoot):
			return "the package's program holds another registration", "", nil
		}
	}
	if !*cloned {
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		*cloned = true
	}
	revision, err := applicationToken()
	if err != nil {
		return "", "", err
	}
	condition := registrationConditionOf(s, c.key, c.facet)
	condition.Pending = false
	if record.State == registration.StateDisabled {
		// The person turned the whole program off: each facet it serves
		// stays off where it lands.
		condition.Disabled = true
	}
	approval := s.programApprovals[c.key]
	question := ""
	if approval.Pending {
		question = approval.Question
	}
	if approval.Revision == record.Revision {
		approval.Revision = revision
	}
	approval.Pending, approval.Question, approval.Review = false, "", ""

	moved := record
	moved.Key, moved.Revision = next, revision
	moved.Source = registration.SourceInstallation
	if moved.State == registration.StatePendingApproval {
		// The installed package is the consent a waiting Keep asked for.
		moved.State = registration.StateEnabled
	}
	moved.Verification, moved.VerificationReason = registration.VerificationUnverified, "identity:unverified"
	if c.image.Proof == identity.ProofBound && c.image.Code.Trusted {
		moved.Verification, moved.VerificationReason = registration.VerificationVerified, ""
	}
	moved.IdentityEvidence = registration.IdentityEvidenceProgram
	moved.Verified = registrationTime(time.Now())
	base := registration.RegistrationSpec{Program: c.file.Declaration.Program}
	if exists {
		// Another name of the same package moved to its program already,
		// in this pass or an earlier one: this facet joins that
		// registration, with its own condition beside the others.
		if base, err = s.programSpec(ctx, next, entries); err != nil {
			return "", "", err
		}
		approval = s.programApprovals[next]
		if approval.Revision == target.Revision {
			approval.Revision = revision
		}
	}
	movedSpec := registrationReplaceFacet(base, withPersonArguments(c.spec, spec, c.facet, nil), c.facet)
	if exists && target.State == registration.StateDisabled {
		// The person turned the package's program off: the name that
		// joins it stays off with it.
		condition.Disabled = true
	}
	if exists {
		moved.State = registrationIntent(movedSpec, mergedConditions(s.programFacetConditions[next], c.facet, condition), target.State)
		if target.State == registration.StateDisabled {
			moved.State = registration.StateDisabled
		}
	}
	s.keepProgramShape(next, moved, movedSpec)
	s.programSources[next] = c.image
	s.programApprovals[next] = approval
	s.programDeclarers[next] = oasetup.DeclaredByInstallation
	if !exists {
		s.programInputDigests[next] = c.input
	}
	s.programCompatibility[next] = append(slices.Clone(s.programCompatibility[next]), c.file)
	// The rules of the old program moved before this edit; the record says
	// so, and a later pass from it carries its Blocks alone.
	if from := identity.NormalizeSubjectProgram(c.old); !slices.Contains(s.programRulesFrom[next], from) {
		if s.programRulesFrom == nil {
			s.programRulesFrom = map[string][]string{}
		}
		s.programRulesFrom[next] = append(slices.Clone(s.programRulesFrom[next]), from)
	}
	// The host binding the facet had goes with it: the person's permits
	// on the host follow it to the package once it serves (carryTakenHosts).
	if c.binding != "" {
		if s.programHostBindingsFrom == nil {
			s.programHostBindingsFrom = map[string]map[string]string{}
		}
		taken := maps.Clone(s.programHostBindingsFrom[next])
		if taken == nil {
			taken = map[string]string{}
		}
		taken[c.facet.Name] = c.binding
		s.programHostBindingsFrom[next] = taken
	}
	s.programFacetSources[next] = withFacetKey(s.programFacetSources[next], c.facet, registrationLegacySource(declarationSourceInstallation))
	s.programFacetDigests[next] = withFacetKey(s.programFacetDigests[next], c.facet, c.digest)
	s.programFacetConditions[next] = mergedConditions(s.programFacetConditions[next], c.facet, condition)

	if err := dropRegistrationFacet(s, c.key, record, spec, c.facet); err != nil {
		return "", "", err
	}
	return "", question, nil
}

// dropRegistrationFacet removes facet from the registration of key, whose
// record and spec the caller read in the same edit: the whole registration
// goes with its last facet. The caller has cloned s's program maps.
func dropRegistrationFacet(s *applicationV3Registrations, key string, record registration.Registration, spec registration.RegistrationSpec, facet registration.FacetReference) error {
	rest := registrationWithoutFacet(spec, facet)
	if registrationFacetCount(rest) == 0 {
		for _, m := range []func(){
			func() { delete(s.programs, key) }, func() { delete(s.legacyPrograms, key) },
			func() { delete(s.programSources, key) }, func() { delete(s.programFiles, key) },
			func() { delete(s.legacyProgramFiles, key) }, func() { delete(s.programDeclarers, key) },
			func() { delete(s.programApprovals, key) }, func() { delete(s.programInputDigests, key) },
			func() { delete(s.programRulesFrom, key) }, func() { delete(s.programHostBindingsFrom, key) },
			func() { delete(s.programFacetSources, key) }, func() { delete(s.programFacetDigests, key) },
			func() { delete(s.programFacetConditions, key) }, func() { delete(s.programCompatibility, key) },
		} {
			m()
		}
		return nil
	}
	oldRevision, err := applicationToken()
	if err != nil {
		return err
	}
	if approval := s.programApprovals[key]; approval.Revision == record.Revision {
		approval.Revision = oldRevision
		s.programApprovals[key] = approval
	}
	record.Revision = oldRevision
	s.keepProgramShape(key, record, rest)
	s.programFacetSources[key] = withoutFacetKey(s.programFacetSources[key], facet)
	s.programFacetDigests[key] = withoutFacetKey(s.programFacetDigests[key], facet)
	s.programFacetConditions[key] = withoutFacetKey(s.programFacetConditions[key], facet)
	s.programCompatibility[key] = slices.DeleteFunc(slices.Clone(s.programCompatibility[key]), func(f providerFile) bool {
		return f.Declaration.Name == facet.Name
	})
	return nil
}

func (c takeover) release() error {
	if c.held == nil {
		return nil
	}
	return c.held()
}

// takeoverMaker is why the package program is not the maker of the old
// registration, "" when it is: its signer equals the signer the old
// registration's image record holds, or both are unsigned and the package
// program passes the administrator-only check.
func takeoverMaker(recorded applicationV3Source, c takeover) string {
	switch {
	case recorded.Proof == identity.ProofBound && c.image.Proof == identity.ProofBound:
		if samePriorPublisher(recorded.Code, c.image.Code) {
			return ""
		}
		return "another publisher signed the package's program"
	case recorded.Proof == identity.ProofUnsigned && c.image.Proof == identity.ProofUnsigned:
		if err := integrationMachineCheck(c.file.Declaration.Program); err != nil {
			return "the unsigned package's program lies in a folder others can change"
		}
		return ""
	case recorded.Proof == identity.ProofUnsigned && c.image.Proof == identity.ProofBound:
		// An unsigned preview the per-machine installation placed counts
		// as the release signer's own: the image record's own path lies
		// in a protected install folder, the package's program carries
		// the runtime's signer, and the tree it stands in passes the
		// administrator-only check.
		if unsignedPreviewOfRelease(recorded, c) {
			return ""
		}
	}
	return "the package's program and the registered program differ in signing"
}

// unsignedPreviewOfRelease reports an unsigned prior program recorded at a
// path inside a protected install folder, or at the package program's own
// path when the package root stands in a protected install folder's engines
// folder, taken over by a package program the runtime's signer signed in a
// tree only an administrator writes.
func unsignedPreviewOfRelease(recorded applicationV3Source, c takeover) bool {
	program := c.file.Declaration.Program
	if recorded.Program == "" || !filepath.IsAbs(recorded.Program) || !standingSameSigner(program) || integrationMachineCheck(program) != nil {
		return false
	}
	samePackage := c.file.PackageRoot != "" && identity.SameSubjectProgram(recorded.Program, program)
	return slices.ContainsFunc(standingInstallFolders(), func(folder string) bool {
		return product.InFolder(recorded.Program, folder) || samePackage && product.InFolder(c.file.PackageRoot, filepath.Join(folder, enginePackagesDir))
	})
}

// withPersonArguments is next, the package declaration's spec, with the
// person's facts of the same provider facet in old kept: the facet's
// arguments follow the package's own, less old's leading arguments that
// previous, the earlier package line, holds, or, with no earlier package
// line, less the leading arguments the package's line repeats. Old's
// models and recipes stay, and the package's models and recipes join them
// under names old does not state. The hosted-model words of old's line move
// into recipes by moved_options.json. Old's engine, device, residency and
// state words stay behind: the package's program serves its own engine from
// its own state folder.
func withPersonArguments(next, old registration.RegistrationSpec, facet registration.FacetReference, previous []string) registration.RegistrationSpec {
	if facet.Kind != registration.FacetKindProvider {
		return next
	}
	i := slices.IndexFunc(next.Providers, func(f registration.ProviderFacet) bool { return f.Name == facet.Name })
	j := slices.IndexFunc(old.Providers, func(f registration.ProviderFacet) bool { return f.Name == facet.Name })
	if i < 0 || j < 0 {
		return next
	}
	from := old.Providers[j]
	next.Providers = slices.Clone(next.Providers)
	merged := &next.Providers[i]
	line := merged.Arguments
	person := personArguments(from.Arguments, line, previous)
	kept, dropped := splitServeWords(person, takeoverDropsFor(facet.Name, person))
	if len(dropped) > 0 {
		takeoverWarning("providers: " + facet.Name + ": the package's line leaves out " + strings.Join(dropped, " ") + ": the package serves its own engine, memory and state")
	}
	merged.Arguments = append(slices.Clone(line), kept...)
	merged.Models = append(slices.Clone(from.Models), slices.DeleteFunc(slices.Clone(merged.Models), func(m registration.ScopedModel) bool {
		return slices.ContainsFunc(from.Models, func(o registration.ScopedModel) bool { return o.Model == m.Model })
	})...)
	merged.Recipes = append(slices.Clone(from.Recipes), slices.DeleteFunc(slices.Clone(merged.Recipes), func(r registration.ModelRecipe) bool {
		return slices.ContainsFunc(from.Recipes, func(o registration.ModelRecipe) bool { return o.Model == r.Model })
	})...)
	merged.Arguments = moveHostedWords(moved.HostedWords, merged.Arguments, []*registration.ProviderFacet{merged}, func(line string) {
		runtimeWarning("providers: " + facet.Name + ": " + line)
	})
	return next
}

// takeoverWarning writes the line that names the words a takeover left out.
var takeoverWarning = runtimeWarning

// takeoverDrops are the serve flags a taken-over line leaves behind.
var takeoverDrops = map[string]bool{argEngine: true, argHold: true, argResidency: true, argState: true}

// takeoverDropsFor is takeoverDrops for the person's words args of facet,
// less each word package_words copies to another facet while args hold that
// facet's words: such a word stays until those words move, and leaves the
// line with them.
func takeoverDropsFor(facet string, args []string) map[string]bool {
	drops := maps.Clone(takeoverDrops)
	for _, r := range moved.PackageWords {
		if r.From != facet || !r.Copy {
			continue
		}
		if _, ok := packageWordsOf(moved.PackageWords, r.Facet, args); ok {
			delete(drops, r.Word)
		}
	}
	return drops
}

// withoutServeWords is args less each flag of drop with its value.
func withoutServeWords(args []string, drop map[string]bool) []string {
	kept, _ := splitServeWords(args, drop)
	return kept
}

// splitServeWords is args less each flag of drop with its value, read as
// walkServeLine reads a serve line, and the words it left out. Words from
// "--" or the first positional argument on stay as written.
func splitServeWords(args []string, drop map[string]bool) (out, dropped []string) {
	out = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		name, _, inline, isFlag := serveFlag(args[i])
		if !isFlag || args[i] == "--" {
			if i == 0 && args[i] == "serve" {
				out = append(out, args[i])
				continue
			}
			return append(out, args[i:]...), dropped
		}
		taken := 1
		switch _, known := serveFlags[name]; {
		case inline || name == argEmbed:
		case known && i+1 < len(args):
			taken = 2
		case !known:
			if _, _, _, next := serveFlagAt(args, i+1); i+1 < len(args) && !next && args[i+1] != "--" {
				taken = 2
			}
		}
		if !drop[name] {
			out = append(out, args[i:i+taken]...)
		} else {
			dropped = append(dropped, args[i:i+taken]...)
		}
		i += taken - 1
	}
	return out, dropped
}

// personArguments is old without its leading arguments that previous holds
// in full, else without the leading arguments line repeats, compared byte
// for byte.
func personArguments(old, line, previous []string) []string {
	if len(previous) > 0 && len(old) >= len(previous) && slices.Equal(old[:len(previous)], previous) {
		return old[len(previous):]
	}
	k := 0
	for k < len(old) && k < len(line) && old[k] == line[k] {
		k++
	}
	return old[k:]
}

// packageOwnRegistration reports that the registration keyed key holds
// only facets of the installed package root root: the installation
// declared it, and every one of its declarations names a program in root.
// A reading of the registry does not keep which root a declaration came
// from, so a later pass reads the programs.
func packageOwnRegistration(s *applicationV3Registrations, key, root string) bool {
	files := s.programCompatibility[key]
	return root != "" && len(files) > 0 && s.programDeclarers[key] == oasetup.DeclaredByInstallation &&
		!slices.ContainsFunc(files, func(f providerFile) bool {
			return !identity.SamePathName(filepath.Dir(f.Declaration.Program), root)
		})
}

// withFacetKey is m with facet set to v, m itself unchanged.
func withFacetKey[V any](m map[registration.FacetReference]V, facet registration.FacetReference, v V) map[registration.FacetReference]V {
	out := maps.Clone(m)
	if out == nil {
		out = map[registration.FacetReference]V{}
	}
	out[facet] = v
	return out
}

// mergedConditions is conditions with facet's condition set.
func mergedConditions(conditions map[registration.FacetReference]registrationFacetCondition, facet registration.FacetReference, condition registrationFacetCondition) map[registration.FacetReference]registrationFacetCondition {
	return withFacetKey(conditions, facet, condition)
}

func withoutFacetKey[V any](m map[registration.FacetReference]V, facet registration.FacetReference) map[registration.FacetReference]V {
	out := maps.Clone(m)
	delete(out, facet)
	return out
}

// inToolsTree reports an absolute program path under folder, compared by
// name with no link followed.
func inToolsTree(program, folder string) bool {
	if program == "" || folder == "" || !filepath.IsAbs(program) {
		return false
	}
	for dir := filepath.Dir(filepath.Clean(program)); ; dir = filepath.Dir(dir) {
		if product.SameFolder(dir, folder) {
			return true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}

// setAsideTakenDeclarations renames each operator declaration of a taken
// name that still names the gone program, so the package's declaration is
// the one the runtime reads. The file stays beside the others under
// <name>.json.taken-over.
func (p *runtimeProviders) setAsideTakenDeclarations(candidates []takeover) {
	for _, c := range candidates {
		path := filepath.Join(p.dir, c.facet.Name+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var f providerFile
		if json.Unmarshal(raw, &f) != nil || f.Declaration.Name != c.facet.Name || !identity.SameSubjectProgram(f.Declaration.Program, c.key) {
			continue
		}
		if err := os.Rename(path, path+".taken-over"); err != nil {
			p.report(fmt.Errorf("engine package %s: the declaration of %s naming %s was not set aside: %w", filepath.Base(c.file.PackageRoot), c.facet.Name, f.Declaration.Program, err))
			continue
		}
		p.report(fmt.Errorf("engine package %s: the declaration of %s naming %s is set aside", filepath.Base(c.file.PackageRoot), c.facet.Name, f.Declaration.Program))
	}
}

// previousPackageLine is the line of the declaration of name a package's
// registration recorded, nil when it recorded none.
func previousPackageLine(recorded []providerFile, name string) []string {
	for _, f := range recorded {
		if f.Declaration.Name == name {
			return f.Declaration.Arguments
		}
	}
	return nil
}

// moveTakenRules moves the rules of the program from to the program to in
// one rights edit, only its Blocks when blocksOnly. Without rights nothing moves and the takeover waits.
func (p *runtimeProviders) moveTakenRules(ctx context.Context, from, to string, sourceStays, blocksOnly bool) error {
	move := p.takeoverRules
	if blocksOnly {
		move = p.takeoverBlocks
	}
	if move == nil {
		return errors.New("rights are not running")
	}
	return move(ctx, from, to, sourceStays)
}

// withdrawKeepQuestion retires the Keep question id a takeover ended, with
// one log line.
func (d *applicationDirectory) withdrawKeepQuestion(ctx context.Context, id string) {
	if retire := d.retireKeepQuestion; retire != nil {
		if err := retire(id); err != nil {
			log.Printf("engine packages: the Keep question %s a takeover ended could not be withdrawn: %v", id, err)
			return
		}
	} else if d.lock(ctx) {
		d.keepRetired = append(d.keepRetired, id)
		d.unlock()
	}
	log.Printf("engine packages: the Keep question %s is withdrawn; the update installed the package that took its registration over", id)
}

// programRulesTaken reports whether the registration of key records that
// a takeover moved the rules of the program old to it.
func (d *applicationDirectory) programRulesTaken(ctx context.Context, key, old string) bool {
	if d == nil || !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	if d.v3 == nil {
		return false
	}
	return slices.Contains(d.v3.programRulesFrom[key], identity.NormalizeSubjectProgram(old))
}

// programImageRecord is the image record the registration key holds.
func (d *applicationDirectory) programImageRecord(ctx context.Context, key string) (applicationV3Source, bool) {
	if d == nil || !d.lock(ctx) {
		return applicationV3Source{}, false
	}
	defer d.unlock()
	if d.v3 == nil {
		return applicationV3Source{}, false
	}
	source, ok := d.v3.programSources[key]
	return source, ok
}

// takeoverSourcesStay reports, per candidate, whether its old registration
// keeps a provider facet after the facets taken before it: true for every
// candidate but the last one that empties that registration.
func takeoverSourcesStay(canonical []providerFile, candidates []takeover) []bool {
	held := map[string]map[string]bool{}
	for _, f := range canonical {
		if f.RegistrationKey == "" {
			continue
		}
		if held[f.RegistrationKey] == nil {
			held[f.RegistrationKey] = map[string]bool{}
		}
		held[f.RegistrationKey][f.Declaration.Name] = true
	}
	taken := map[string]map[string]bool{}
	last := map[string]int{}
	for i, c := range candidates {
		if taken[c.key] == nil {
			taken[c.key] = map[string]bool{}
		}
		taken[c.key][c.facet.Name] = true
		last[c.key] = i
	}
	stays := make([]bool, len(candidates))
	for i, c := range candidates {
		emptied := last[c.key] == i
		for name := range held[c.key] {
			if !taken[c.key][name] {
				emptied = false
			}
		}
		stays[i] = !emptied
	}
	return stays
}

// waitingKeepEnds reports whether the takeover may end a waiting Keep: the
// pending revision came from one of the runtime's operator programs, the
// person's own command, or the waiting facet equals, field for field, the
// facet of the last revision that served. Any other waiting record keeps
// its question.
func waitingKeepEnds(s *applicationV3Registrations, c takeover, pending registration.RegistrationSpec) bool {
	if declarer := s.programDeclarers[c.key]; c.operator != nil && filepath.IsAbs(declarer) && c.operator(declarer) {
		return true
	}
	served := s.programApprovals[c.key].Served
	if served == "" {
		return false
	}
	last, err := registration.DecodeRegistration([]byte(served))
	if err != nil {
		return false
	}
	i := slices.IndexFunc(last.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == c.facet.Name })
	j := slices.IndexFunc(pending.Providers, func(f registration.ProviderFacet) bool { return f.Name == c.facet.Name })
	return i >= 0 && j >= 0 && reflect.DeepEqual(cloneProviderFacet(last.Spec.Providers[i]), cloneProviderFacet(pending.Providers[j]))
}

// takeoverOperator reports a recorded declarer that is one of the runtime's
// operator programs: by its path, or, after the installation moved, by the
// path the move maps it to in the running installation's tools folder
// (installMove.path), which the runtime reads from its own installation and
// never from the registration.
func (p *runtimeProviders) takeoverOperator() func(string) bool {
	operator := p.operatorCaller
	if operator == nil {
		return nil
	}
	m, moved := p.installMove()
	return func(declarer string) bool {
		if operator(declarer) {
			return true
		}
		if !moved {
			return false
		}
		at, ok := m.path(declarer)
		return ok && operator(at)
	}
}
