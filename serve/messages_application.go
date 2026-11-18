package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

var errMessageApplicationUnknown = errors.New("message application unregistered")
var errMessageApplicationUnavailable = errors.New("message application unavailable")
var errMessageApplicationAmbiguous = errors.New("message application ambiguous")

// Resolve only registered helper identity, never inboxes, presence or bodies.
// A registered name written exactly as asked decides first. A registered
// name that matches only under Unicode simple case folding comes after the
// receivers' declared words, and, when it is no enrolled receiver, after an
// enrolled receiver's title too. Two registrations whose names differ only
// by case answer ambiguous. The first rule that matches
// decides: an exact registration; a family alias
// with one current kept image; a messaging receiver's registration title or
// declared program name; a messaging receiver's declared other name.
// Registration without usable enrollment remains unavailable, never absent.
func (d *applicationDirectory) resolveMessageApplication(ctx context.Context, name string) (string, error) {
	return d.resolveMessageApplicationWith(ctx, name, nativecli.AgentApplicationBase, nativecli.AgentApplicationName)
}

func (d *applicationDirectory) resolveMessageApplicationWith(ctx context.Context, name string, family func(string) string, imageName func(string) string) (string, error) {
	name = strings.TrimSpace(name)
	if !d.lock(ctx) {
		return "", ctx.Err()
	}
	var exact []string
	names := map[string]bool{}
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		for key := range legacy {
			names[key] = true
		}
		if d.v3 != nil {
			for key, entry := range d.v3.entries {
				if entry.servesApplication(key) {
					names[key] = true
				}
			}
		}
		exact = registeredNamesFolded(names, name)
		return nil
	})
	d.unlock()
	if err != nil {
		return "", errMessageApplicationUnavailable
	}
	if len(exact) > 1 {
		// Two registered names that differ only by case both match.
		return "", errMessageApplicationAmbiguous
	}
	if len(exact) == 1 {
		if exact[0] != name {
			// A registered name that matches only without regard to case
			// comes after the words receivers declare for themselves.
			// Only a word no receiver declares or guards goes to it; a
			// directory that cannot be read answers as it is.
			if receiver, err := d.resolveMessageReceiverWord(ctx, name, false); !errors.Is(err, errMessageApplicationUnknown) {
				return receiver, err
			}
			// A case-only match that is no enrolled receiver leaves the word
			// to an enrolled receiver's title, as for a word nobody
			// registered; with none, the registered name stays the answer.
			agents, err := d.messagingAgents(ctx)
			if err != nil {
				return "", err
			}
			if !slices.ContainsFunc(agents, func(a messagePartyAgent) bool { return a.name == exact[0] }) {
				if receiver, err := d.resolveMessageReceiverWord(ctx, name, true); !errors.Is(err, errMessageApplicationUnknown) {
					return receiver, err
				}
			}
		}
		name = exact[0]
		// An exact registration that is no enrolled receiver, such as a
		// desktop host under an agent's short name or a helper turned off,
		// yields only to an honoured receiver's declared word; no title
		// takes it, and with none it stays the answer.
		agents, err := d.messagingAgents(ctx)
		if err != nil || slices.ContainsFunc(agents, func(a messagePartyAgent) bool { return a.name == name }) {
			return name, nil
		}
		if receiver, err := d.resolveMessageReceiverWord(ctx, name, false); err == nil || errors.Is(err, errMessageApplicationAmbiguous) {
			return receiver, err
		}
		return name, nil
	}
	// Helper names are lowercase, so a word matches a family in any case.
	folded := strings.ToLower(name)
	base := family(folded)
	if base != folded || base == "" {
		return d.resolveMessageReceiverWord(ctx, name, true)
	}
	registered := false
	var choices []string
	ordered := make([]string, 0, len(names))
	for key := range names {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	for _, key := range ordered {
		if family(key) != base {
			continue
		}
		registered = true
		var image applicationAgentImage
		current := d.currentAgentEnrollmentImage(ctx, key, &image)
		if current.Outcome != applications.OutcomePage || current.Enrollment == nil || current.Enrollment.State != applications.AgentEnrollmentStateEnrolled || imageName(filepath.Base(image.Program)) != key {
			continue
		}
		choices = append(choices, key)
	}
	if len(choices) == 1 {
		return choices[0], nil
	}
	if len(choices) > 1 {
		return "", errMessageApplicationAmbiguous
	}
	if registered {
		return "", errMessageApplicationUnavailable
	}
	return "", errMessageApplicationUnknown
}

// registeredNamesFolded lists the registered names equal to word under
// Unicode simple case folding, in sorted order.
func registeredNamesFolded(names map[string]bool, word string) []string {
	var out []string
	for key := range names {
		if strings.EqualFold(key, word) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// receiverWordFacts are the words one registration declares, and how far
// its agent_host declaration counts.
type receiverWordFacts struct {
	titles, programs, others []string
	honoured, pending        bool
}

// declares reports whether the registration declares word in any of its
// words that count: titles always, program words and other names only with
// an honoured or pending agent_host.
func (f receiverWordFacts) declares(word string) bool {
	if messageWordMatches(word, f.titles) {
		return true
	}
	return (f.honoured || f.pending) && (messageWordMatches(word, f.programs) || messageWordMatches(word, f.others))
}

// guards reports whether the registration keeps word from every title: an
// honoured or pending agent_host declares it in its title, program words or
// other names. A registration with neither guards no word.
func (f receiverWordFacts) guards(word string) bool {
	return (f.honoured || f.pending) && f.declares(word)
}

// receiverWordFileLocked is name's kept manifest file. Callers hold d.mu.
func (d *applicationDirectory) receiverWordFileLocked(name string) (applicationV3ManifestFile, bool) {
	if d.keptManifestFile != nil {
		return d.keptManifestFile(name)
	}
	if d.v3 == nil {
		return applicationV3ManifestFile{}, false
	}
	file, ok := d.v3.files[name]
	return file, ok
}

// receiverWordFactsLocked reads name's title and its kept agent_host
// declaration in any registration state. Callers hold d.mu.
func (d *applicationDirectory) receiverWordFactsLocked(name string) receiverWordFacts {
	var f receiverWordFacts
	if desc, ok := d.descriptors[name]; ok {
		f.titles = append(f.titles, desc.Title, d.displayTitleLocked(desc))
	}
	file, ok := d.receiverWordFileLocked(name)
	if !ok || file.Panel == nil {
		return f
	}
	panel, err := parseKeptPanel(file.Panel, name, file.Raw)
	if err != nil || panel == nil || panel.AgentHost == nil {
		return f
	}
	host := panel.AgentHost
	program := strings.ReplaceAll(host.Program, "\\", "/")
	program = program[strings.LastIndex(program, "/")+1:]
	f.programs = append(f.programs, strings.TrimSuffix(program, filepath.Ext(program)))
	for _, other := range host.Programs {
		f.programs = append(f.programs, other, strings.TrimSuffix(other, filepath.Ext(other)))
	}
	f.others = host.OtherNames
	f.honoured, f.pending = d.agentHostVerdictStateLocked(name, file.Source.FileKey, agentHostProof(file))
	return f
}

// resolveMessageReceiverWord matches a word against the registrations' own
// words, in order: an enrolled honoured receiver's title or program words;
// its other names; then, with titles allowed, any enrolled receiver's title.
// A word an honoured or pending registration declares, and no rule above
// takes, answers unavailable. Within one
// helper's generations only the current image counts. Two or more receivers
// matching in the deciding rule are ambiguous.
func (d *applicationDirectory) resolveMessageReceiverWord(ctx context.Context, word string, titles bool) (string, error) {
	if word == "" {
		return "", errMessageApplicationUnknown
	}
	agents, err := d.messagingAgents(ctx)
	if err != nil {
		return "", err
	}
	receivers := map[string]bool{}
	for _, agent := range agents {
		if nativecli.VersionedAgentImages() {
			var image applicationAgentImage
			current := d.currentAgentEnrollmentImage(ctx, agent.name, &image)
			if current.Outcome != applications.OutcomePage || current.Enrollment == nil || !currentGeneration(agent.name, image.Program) {
				continue
			}
		}
		receivers[agent.name] = true
	}
	if !d.lockRead(ctx) {
		return "", ctx.Err()
	}
	registered := map[string]bool{}
	for name := range d.descriptors {
		registered[name] = true
	}
	if d.v3 != nil {
		for name := range d.v3.files {
			registered[name] = true
		}
	}
	var byDeclared, byOther, byTitle []string
	guarded := false
	for name := range registered {
		f := d.receiverWordFactsLocked(name)
		if !receivers[name] {
			guarded = guarded || f.guards(word)
			continue
		}
		switch {
		case f.honoured && (messageWordMatches(word, f.titles) || messageWordMatches(word, f.programs)):
			byDeclared = append(byDeclared, name)
		case f.honoured && messageWordMatches(word, f.others):
			byOther = append(byOther, name)
		case messageWordMatches(word, f.titles):
			byTitle = append(byTitle, name)
			guarded = guarded || f.pending
		case f.pending && f.declares(word):
			guarded = true
		}
	}
	d.mu.RUnlock()
	for _, matched := range [][]string{byDeclared, byOther} {
		switch {
		case len(matched) == 1:
			return matched[0], nil
		case len(matched) > 1:
			return "", errMessageApplicationAmbiguous
		}
	}
	if guarded {
		return "", errMessageApplicationUnavailable
	}
	if !titles {
		return "", errMessageApplicationUnknown
	}
	switch {
	case len(byTitle) == 1:
		return byTitle[0], nil
	case len(byTitle) > 1:
		return "", errMessageApplicationAmbiguous
	}
	return "", errMessageApplicationUnknown
}

// messagingAgents are the enrolled messaging receivers, read as a listing
// reads them.
func (d *applicationDirectory) messagingAgents(ctx context.Context) ([]messagePartyAgent, error) {
	if roles := d.roles.Load(); (roles == nil || roles.messaging == nil) && d.v3 != nil {
		if err := d.refreshRoles(ctx); err != nil {
			return nil, errMessageApplicationUnavailable
		}
		if err := d.refreshMessageParties(ctx); err != nil {
			return nil, errMessageApplicationUnavailable
		}
	}
	roles := d.roles.Load()
	if roles == nil || roles.messaging == nil {
		return nil, nil
	}
	if err := roles.messaging.current(ctx); err != nil {
		return nil, errMessageApplicationUnavailable
	}
	return roles.messaging.agents, nil
}

// messageWordMatches reports whether word equals one of names, trimmed of
// spaces at both ends and without regard to case.
func messageWordMatches(word string, names []string) bool {
	word = strings.TrimSpace(word)
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" && strings.EqualFold(name, word) {
			return true
		}
	}
	return false
}

// currentGeneration reports whether program, a registration's current
// enrolled image on a system that publishes versioned helper images, is
// that registration's own generation. A versioned helper registers as its
// version base followed by "-" and 32 lowercase hex digits, and its image
// file carries that name, or that name continued by more hex digits of the
// same digest. Any other registration's image file carries its name.
func currentGeneration(name, program string) bool {
	leaf := filepath.Base(strings.ReplaceAll(program, "\\", "/"))
	if leaf == name {
		return true
	}
	if _, digest, ok := strings.Cut(name[max(0, len(name)-33):], "-"); !ok || len(digest) != 32 || !lowerHexDigits(digest) {
		return false
	}
	rest, ok := strings.CutPrefix(leaf, name)
	return ok && lowerHexDigits(rest)
}

func lowerHexDigits(text string) bool {
	return text != "" && strings.Trim(text, "0123456789abcdef") == ""
}
