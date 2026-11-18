package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The kept-wake record lists the start rules the update carried from a
// 0.9.0 recipe permit whose woken turns ran with each chat's own settings.
// The runtime alone writes it, through the rights edit that writes the rule.
// An entry holds the digests the rule and its source rule may have; it
// counts only while both rules still have one of them.

// keptWakeFile is the record's name beside the rights file.
const keptWakeFile = "kept-wake.json"

// keptWakeVersion is the record's format version.
const keptWakeVersion = 1

// keptWakeLabel starts the label of a carry whose written rule gets a
// kept-wake entry; the receiver's program follows it.
const keptWakeLabel = "kept-wake:"

// keptWakeLabelFor labels a kept-wake carry toward the receiver program.
func keptWakeLabelFor(receiver string) string { return keptWakeLabel + receiver }

type keptWakeRecord struct {
	Version int             `json:"version"`
	Entries []keptWakeEntry `json:"entries"`
}

type keptWakeEntry struct {
	Subjects []rwire.Subject `json:"subjects"`
	Action   string          `json:"action"`
	Resource string          `json:"resource"`
	From     string          `json:"from"`
	Rule     []string        `json:"rule"`
	Source   []string        `json:"source"`
	// Receivers are the receiver's program at the carry and the programs
	// its rules moved to since. An entry without one is not kept.
	Receivers []string `json:"receivers,omitempty"`
}

// keptWakes is the record of one runtime.
type keptWakes struct {
	mu   sync.Mutex
	path string
}

// kept is r's kept-wake record, set as the policy's rule write observer at
// first use; nil when the policy keeps no state file.
func (r *runtimeRights) kept() *keptWakes {
	if r == nil {
		return nil
	}
	r.keptWakesOnce.Do(func() {
		if r.policy == nil || r.policy.Folder() == "" {
			return
		}
		r.keptWakes = &keptWakes{path: filepath.Join(r.policy.Folder(), keptWakeFile)}
		r.policy.ObserveRuleWrites(r.keptWakes.observe)
	})
	return r.keptWakes
}

// change rewrites the record through edit, which reports whether it changed
// anything. A record that is missing, unreadable or of another version
// starts empty.
func (k *keptWakes) change(edit func(*keptWakeRecord) bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return cas.Change(k.path, func(data []byte) ([]byte, error) {
		rec := decodeKeptWakes(data)
		if !edit(&rec) {
			return data, nil
		}
		rec.Version = keptWakeVersion
		return json.Marshal(rec)
	})
}

func decodeKeptWakes(data []byte) keptWakeRecord {
	var rec keptWakeRecord
	if len(data) == 0 || json.Unmarshal(data, &rec) != nil || rec.Version != keptWakeVersion {
		return keptWakeRecord{Version: keptWakeVersion}
	}
	return rec
}

// observe is the rights policy's observer of rules written from other
// rules. A labelled carry gets an entry; a moved or copied rule adds its new
// digest to every entry that holds its former one. Writes that concern no
// entry leave the record untouched and never fail the edit.
func (k *keptWakes) observe(_ context.Context, writes []rights.RuleWrite) error {
	if !k.concerns(writes) {
		return nil
	}
	return k.change(func(rec *keptWakeRecord) bool {
		changed := false
		for _, w := range writes {
			receiver, labelled := strings.CutPrefix(w.Label, keptWakeLabel)
			switch {
			case labelled && receiver != "" && !w.Move:
				rec.Entries = slices.DeleteFunc(rec.Entries, func(e keptWakeEntry) bool { return e.sameRule(w.Subject, w.Action, w.Resource) })
				rec.Entries = append(rec.Entries, keptWakeEntry{Subjects: []rwire.Subject{w.Subject}, Action: w.Action, Resource: w.Resource, From: w.From,
					Rule: []string{w.Written}, Source: []string{w.Source}, Receivers: []string{receiver}})
				changed = true
			case w.Move:
				for i := range rec.Entries {
					e := &rec.Entries[i]
					if e.receiverIs(w.FromSubject.Program) && !e.receiverIs(w.Subject.Program) {
						e.Receivers = append(e.Receivers, w.Subject.Program)
						changed = true
					}
					if slices.Contains(e.Rule, w.Source) && !slices.Contains(e.Rule, w.Written) {
						e.Rule = append(e.Rule, w.Written)
						e.Subjects = append(e.Subjects, w.Subject)
						changed = true
					}
					if slices.Contains(e.Source, w.Source) && !slices.Contains(e.Source, w.Written) {
						e.Source = append(e.Source, w.Written)
						changed = true
					}
				}
			}
		}
		return changed
	})
}

// concerns reports whether writes hold a labelled carry or a moved rule
// whose source an entry of the record holds. A record that cannot be read
// holds no entry.
func (k *keptWakes) concerns(writes []rights.RuleWrite) bool {
	var rec *keptWakeRecord
	for _, w := range writes {
		if receiver, labelled := strings.CutPrefix(w.Label, keptWakeLabel); labelled && receiver != "" && !w.Move {
			return true
		}
		if !w.Move {
			continue
		}
		if rec == nil {
			k.mu.Lock()
			data, err := os.ReadFile(k.path)
			k.mu.Unlock()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("messages: the kept-wake record could not be read", "error", err)
			}
			read := decodeKeptWakes(data)
			rec = &read
		}
		for _, e := range rec.Entries {
			if slices.Contains(e.Rule, w.Source) || slices.Contains(e.Source, w.Source) || e.receiverIs(w.FromSubject.Program) {
				return true
			}
		}
	}
	return false
}

func (e keptWakeEntry) sameRule(s rwire.Subject, action, resource string) bool {
	if e.Action != action || e.Resource != resource {
		return false
	}
	for _, held := range e.Subjects {
		if held.Account == s.Account && identity.SameSubjectProgram(held.Program, s.Program) {
			return true
		}
	}
	return false
}

// withoutSubject is e without subject's program and the rule digest listed
// beside it.
func (e keptWakeEntry) withoutSubject(subject rwire.Subject) keptWakeEntry {
	var subjects []rwire.Subject
	var rules []string
	for i, held := range e.Subjects {
		if held.Account == subject.Account && identity.SameSubjectProgram(held.Program, subject.Program) {
			continue
		}
		subjects = append(subjects, held)
		if i < len(e.Rule) {
			rules = append(rules, e.Rule[i])
		}
	}
	e.Subjects, e.Rule = subjects, rules
	return e
}

// receiverIs reports whether program is the receiver the entry was carried
// toward or one its rules moved to.
func (e keptWakeEntry) receiverIs(program string) bool {
	if program == "" {
		return false
	}
	for _, held := range e.Receivers {
		if identity.SameSubjectProgram(held, program) {
			return true
		}
	}
	return false
}

// holds reports whether the record has an entry for subject's live rule on
// action and resource, carried toward receiver, whose rule and source
// digests are those policy stores now. The matching entry keeps only those
// digests. A live entry carried toward another receiver stays as it is. Any
// other entry for the same rule that does not match loses subject and the
// rule digest listed with it, and goes once no subject is left. When a rule cannot be read, or
// ctx ends, holds reports false and leaves the record as it is.
func (k *keptWakes) holds(ctx context.Context, policy *rights.DecisionPolicy, subject rwire.Subject, action, resource, receiver string) bool {
	rule, ok, err := policy.RuleDigest(ctx, subject, action, resource)
	if err != nil {
		slog.Warn("messages: the start rule could not be read for the kept wake", "error", err)
		return false
	}
	if !ok {
		rule = ""
	}
	held := false
	var readErr error
	err = k.change(func(rec *keptWakeRecord) bool {
		changed := false
		sources := map[string]string{}
		for _, e := range rec.Entries {
			if !e.sameRule(subject, action, resource) {
				continue
			}
			if _, done := sources[e.From]; done {
				continue
			}
			source, okSource, err := policy.RuleDigest(ctx, subject, action, e.From)
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				readErr = err
				return false
			}
			if !okSource {
				source = ""
			}
			sources[e.From] = source
		}
		kept := rec.Entries[:0]
		for _, e := range rec.Entries {
			if !e.sameRule(subject, action, resource) {
				kept = append(kept, e)
				continue
			}
			source := sources[e.From]
			live := rule != "" && source != "" && slices.Contains(e.Rule, rule) && slices.Contains(e.Source, source)
			if !held && live && e.receiverIs(receiver) {
				held = true
				kept = append(kept, e)
				continue
			}
			// Another receiver asking about a live entry learns it is not
			// kept and leaves it to its own receiver.
			if live && !e.receiverIs(receiver) {
				kept = append(kept, e)
				continue
			}
			changed = true
			if e = e.withoutSubject(subject); len(e.Subjects) > 0 {
				kept = append(kept, e)
			}
		}
		rec.Entries = kept
		for i := range rec.Entries {
			e := &rec.Entries[i]
			if held && e.sameRule(subject, action, resource) && (len(e.Subjects) != 1 || len(e.Rule) != 1 || len(e.Source) != 1) {
				source := sources[e.From]
				e.Subjects, e.Rule, e.Source = []rwire.Subject{subject}, []string{rule}, []string{source}
				changed = true
			}
		}
		return changed
	})
	if readErr != nil {
		slog.Warn("messages: a source rule could not be read for the kept wake", "error", readErr)
		return false
	}
	if err != nil {
		slog.Warn("messages: the kept-wake record could not be updated", "error", err)
		return false
	}
	return held
}

// followReceivers adds to every entry the program each of its receivers
// moved to, as path maps a moved installation. A receiver that holds no rule
// of its own moves with its installation here; a receiver whose rules move
// is followed through observe as well.
func (k *keptWakes) followReceivers(path func(string) (string, bool)) error {
	if k == nil {
		return nil
	}
	return k.change(func(rec *keptWakeRecord) bool {
		changed := false
		for i := range rec.Entries {
			e := &rec.Entries[i]
			for _, held := range e.Receivers {
				if moved, ok := path(held); ok && !e.receiverIs(moved) {
					e.Receivers = append(e.Receivers, moved)
					changed = true
				}
			}
		}
		return changed
	})
}

// finishStartupCarry marks the start's carry of earlier start permits done.
func (r *runtimeRights) finishStartupCarry() {
	if r == nil || r.startupCarried == nil {
		return
	}
	r.startupCarriedOnce.Do(func() { close(r.startupCarried) })
}

// awaitStartupCarry waits for the start's carry of earlier start permits,
// and reports false when ctx ends first.
func (r *runtimeRights) awaitStartupCarry(ctx context.Context) bool {
	if r.startupCarried == nil {
		return true
	}
	select {
	case <-r.startupCarried:
		return true
	case <-ctx.Done():
		return false
	}
}

// dropFamily deletes the entries whose resource starts with family.
func (k *keptWakes) dropFamily(family string) {
	err := k.change(func(rec *keptWakeRecord) bool {
		n := len(rec.Entries)
		rec.Entries = slices.DeleteFunc(rec.Entries, func(e keptWakeEntry) bool { return strings.HasPrefix(e.Resource, family) })
		return len(rec.Entries) != n
	})
	if err != nil {
		slog.Warn("messages: the kept-wake record could not be updated", "error", err)
	}
}

// drop deletes the entry for subject's rule on action and resource.
func (k *keptWakes) drop(subject rwire.Subject, action, resource string) {
	err := k.change(func(rec *keptWakeRecord) bool {
		n := len(rec.Entries)
		rec.Entries = slices.DeleteFunc(rec.Entries, func(e keptWakeEntry) bool { return e.sameRule(subject, action, resource) })
		return len(rec.Entries) != n
	})
	if err != nil {
		slog.Warn("messages: the kept-wake record could not be updated", "error", err)
	}
}
