package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"time"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// takeoverNotesFile holds the takeovers of legacy entries that have not
// finished. It sits beside self-registered.json, whose format earlier
// runtimes read strictly, so that file keeps only fields they know.
const (
	takeoverNotesFile  = "takeovers.json"
	takeoverNotesLimit = 1 << 20
)

// takeoverNote is one app's unfinished takeover: the account it belongs to,
// the installed program taking the legacy entry's place, the person's mark
// as the legacy entry held it, and the legacy entry it was bound to.
type takeoverNote struct {
	Account    string                      `json:"account"`
	Program    string                      `json:"program"`
	Mark       selfMark                    `json:"mark"`
	Descriptor wire.ApplicationDescriptor  `json:"descriptor"`
	Binding    string                      `json:"binding"`
	Host       *registrationwire.AgentHost `json:"host,omitempty"`
}

func (d *applicationDirectory) takeoverNotesPath() string {
	return filepath.Join(d.dir, takeoverNotesFile)
}

func decodeTakeoverNotes(raw []byte) (map[string]takeoverNote, error) {
	notes := map[string]takeoverNote{}
	if raw == nil {
		return notes, nil
	}
	if err := json.Unmarshal(raw, &notes); err != nil {
		return nil, err
	}
	return notes, nil
}

// writeTakeoverNoteLocked records e's takeover by the installed program to
// before the legacy entry goes.
func (d *applicationDirectory) writeTakeoverNoteLocked(ctx context.Context, e *legacyEnrollment, to string) error {
	note := takeoverNote{Account: d.owner, Program: identity.NormalizeSubjectProgram(to), Mark: e.mark,
		Descriptor: e.before.descriptor, Binding: e.before.binding, Host: e.before.host}
	err := rawcas.ChangeLimitContext(ctx, d.takeoverNotesPath(), takeoverNotesLimit, func(raw []byte) ([]byte, error) {
		notes, err := decodeTakeoverNotes(raw)
		if err != nil {
			// An unreadable note file holds no takeover this one can finish.
			slog.Warn("applications: the takeover notes were unreadable and are replaced", "error", err)
			notes = map[string]takeoverNote{}
		}
		next := maps.Clone(notes)
		next[e.name] = note
		return json.Marshal(next)
	})
	if err == nil {
		e.noted = true
	}
	return err
}

// errTakeoverHeld holds a takeover back for one pass: the person's answers
// that prove its note cannot be read now. The note stays and the
// next pass tries again.
var errTakeoverHeld = errors.New("applications: the takeover waits until its note and answers can be read")

// takeoverNoteLocked is the unfinished takeover of name by program, or nil.
// A note that cannot carry logs its cause, is dropped and reads as none. A
// note whose answers cannot be read now returns errTakeoverHeld.
func (d *applicationDirectory) takeoverNoteLocked(ctx context.Context, name, program string) (*legacyEnrollment, error) {
	raw, err := rawcas.ReadLimitContext(ctx, d.takeoverNotesPath(), takeoverNotesLimit)
	if errors.Is(err, rawcas.ErrTooLarge) {
		d.setTakeoverNotesAside(name, err)
		return nil, nil
	}
	if err != nil {
		// The file is kept; registration goes on, and a later pass that reads
		// the note finishes the carry.
		slog.Warn("applications: the takeover notes cannot be read; registration goes on without them", "app", name, "error", err)
		return nil, nil
	}
	notes, err := decodeTakeoverNotes(raw)
	if err != nil {
		d.setTakeoverNotesAside(name, err)
		return nil, nil
	}
	note, ok := notes[name]
	if !ok {
		return nil, nil
	}
	if !identity.SameSubjectProgram(note.Program, program) {
		return nil, nil
	}
	cause, held := d.takeoverNoteRefusal(note)
	if held {
		slog.Warn("applications: a takeover note cannot be proven now; it stays and the takeover waits", "app", name, "cause", cause)
		return nil, errTakeoverHeld
	}
	if cause != "" {
		slog.Warn("applications: a takeover note is dropped and connects nobody", "app", name, "cause", cause)
		d.dropTakeoverNoteLocked(ctx, name)
		return nil, nil
	}
	before := movedAgentEntry{descriptor: note.Descriptor, binding: note.Binding, ok: true, host: note.Host}
	return &legacyEnrollment{name: name, before: before, mark: note.Mark, noted: true}, nil
}

// dropTakeoverNoteLocked removes name's takeover note after its carry.
func (d *applicationDirectory) dropTakeoverNoteLocked(ctx context.Context, name string) {
	err := rawcas.ChangeLimitContext(ctx, d.takeoverNotesPath(), takeoverNotesLimit, func(raw []byte) ([]byte, error) {
		notes, err := decodeTakeoverNotes(raw)
		if err != nil {
			return nil, err
		}
		if _, ok := notes[name]; !ok {
			return raw, nil
		}
		delete(notes, name)
		if len(notes) == 0 {
			return nil, rawcas.Delete
		}
		return json.Marshal(notes)
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("applications: a finished takeover's note stayed; the next pass removes it", "app", name, "error", err)
	}
}

// takeoverNoteRefusal names why note's mark cannot carry, or "" when the
// mark is valid, belongs to the owner and the act it rests on still proves
// it: the person's answered question, their Turn on, or their install. held
// is true when that proof cannot be read now.
func (d *applicationDirectory) takeoverNoteRefusal(note takeoverNote) (cause string, held bool) {
	m := note.Mark
	switch {
	case note.Account != d.owner || m.Agent == nil || m.Agent.Account != d.owner:
		return "another account", false
	case !m.valid() || !enrolledMark(m):
		return "the mark is not a valid enrollment", false
	case m.Agent.basis() == agentBasisQuestion && m.Question != "" && d.agentQuestions == nil:
		return "the person's answers are not open", true
	}
	proven, err := d.agentEvidence(m)
	if err != nil {
		return "the proof of the person's act cannot be read: " + err.Error(), true
	}
	if !proven {
		return "the person's " + m.Agent.basis() + " no longer proves the mark", false
	}
	return "", false
}

// setTakeoverNotesAside moves a takeover notes file that does not decode or
// is over its limit aside, so the pass goes on as if there were no note.
func (d *applicationDirectory) setTakeoverNotesAside(name string, cause error) {
	aside, err := rawcas.SetAside(d.takeoverNotesPath(), takeoverNotesLimit, func(raw []byte) bool {
		_, err := decodeTakeoverNotes(raw)
		return err != nil
	}, time.Now())
	slog.Warn("applications: the takeover notes are damaged and set aside; no takeover resumes", "app", name, "cause", cause, "kept", aside, "error", err)
}
