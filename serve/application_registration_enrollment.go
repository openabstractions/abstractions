package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
)

// An app's enrollment is its registration plus the person's consent. The
// registration enrollment record holds, by app name, the enrolled agent
// registrations: the registration revision, the program and its file key,
// the binding, and the person's answer. The runtime writes it beside every
// self-mark write; message admission reads it.

// registrationEnrollmentFile holds the registration enrollments.
const registrationEnrollmentFile = "registration-enrollments.json"

const registrationEnrollmentLimit = 256 << 10

// registrationEnrollment is one enrolled agent registration.
type registrationEnrollment struct {
	RegistrationRevision string        `json:"registration_revision"`
	Program              string        `json:"program"`
	ProgramKey           string        `json:"program_key"`
	Account              string        `json:"account"`
	Binding              string        `json:"binding"`
	Question             string        `json:"question"`
	AnsweredMs           int64         `json:"answered_ms"`
	UpdateProof          string        `json:"update_proof,omitempty"`
	Identity             string        `json:"identity"`
	KeptMs               int64         `json:"kept_ms"`
	ImageHash            string        `json:"image_hash,omitempty"`
	Basis                string        `json:"basis,omitempty"`
	TurnedOnBy           string        `json:"turned_on_by,omitempty"`
	TurnedOnRevision     string        `json:"turned_on_revision,omitempty"`
	Install              string        `json:"install,omitempty"`
	Signer               *helperSigner `json:"signer,omitempty"`
	// Publisher and Trusted are the enrolled image's publisher, as its mark
	// holds them; admission compares a signed image with them.
	Publisher string `json:"publisher,omitempty"`
	Trusted   bool   `json:"trusted,omitempty"`
}

// registrationEnrollmentsOf projects the enrolled agent marks.
func registrationEnrollmentsOf(marks map[string]selfMark) map[string]registrationEnrollment {
	out := map[string]registrationEnrollment{}
	for name, m := range marks {
		a := m.Agent
		if m.Kind != "agent" || a == nil || a.State != "enrolled" || a.Activation != nil || m.Removing {
			continue
		}
		out[name] = registrationEnrollment{RegistrationRevision: m.RegistrationRevision, Program: m.Program, ProgramKey: m.ProgramKey,
			Account: a.Account, Binding: a.Binding, Question: m.Question, AnsweredMs: a.AnsweredMs, UpdateProof: a.UpdateProof,
			Identity: m.agentEnrollmentIdentity(), KeptMs: m.agentEnrollmentKeptMs(), ImageHash: a.ImageHash, Basis: a.Basis, TurnedOnBy: a.TurnedOnBy, TurnedOnRevision: a.TurnedOnRevision, Install: a.Install, Signer: a.Signer,
			Publisher: m.Publisher, Trusted: m.Trusted}
	}
	return out
}

// mark is the enrolled agent mark admission reads for e.
func (e registrationEnrollment) mark() selfMark {
	answeredBy := asks.AnsweredByOperator
	if e.Basis == agentBasisTurnOn || e.Basis == agentBasisInstall {
		answeredBy = ""
	}
	agent := &applicationAgentMark{Account: e.Account, Binding: e.Binding, State: "enrolled", AnsweredBy: answeredBy, TurnedOnBy: e.TurnedOnBy,
		AnsweredMs: e.AnsweredMs, UpdateProof: e.UpdateProof, EnrollmentIdentity: e.Identity, ImageHash: e.ImageHash, Basis: e.Basis, TurnedOnRevision: e.TurnedOnRevision, Install: e.Install, Signer: e.Signer}
	if e.KeptMs > 0 && e.KeptMs != e.AnsweredMs {
		agent.KeptRelease = &agentKeptRelease{AnsweredMs: e.KeptMs}
	}
	return selfMark{Kind: "agent", Agent: agent, RegistrationRevision: e.RegistrationRevision, Question: e.Question, Program: e.Program, ProgramKey: e.ProgramKey,
		Publisher: e.Publisher, Trusted: e.Trusted}
}

// registrationEnrollmentChange writes the registration enrollments after a
// self-mark write; tests replace it.
var registrationEnrollmentChange = cas.ChangeLimitContext

// narrowRegistrationEnrollments runs before a self-mark write. It removes
// each registration enrollment that marks no longer hold, so a revoked
// enrollment admits nothing even when the write after the self marks fails.
// An error leaves the self marks unwritten.
func (d *applicationDirectory) narrowRegistrationEnrollments(ctx context.Context, marks map[string]selfMark) error {
	held := registrationEnrollmentsOf(marks)
	return cas.ChangeLimitContext(ctx, filepath.Join(d.dir, registrationEnrollmentFile), registrationEnrollmentLimit, func(current []byte) ([]byte, error) {
		prior := map[string]registrationEnrollment{}
		if current == nil || json.Unmarshal(current, &prior) != nil {
			return current, nil
		}
		narrowed := maps.Clone(prior)
		maps.DeleteFunc(narrowed, func(name string, e registrationEnrollment) bool {
			next, ok := held[name]
			return !ok || next != e
		})
		if len(narrowed) == len(prior) {
			return current, nil
		}
		return json.Marshal(narrowed)
	})
}

// repairRegistrationEnrollments writes the enrollments of the self marks
// the directory opened with. A runtime that wrote the self marks without
// them leaves them behind; they follow the marks at start.
func (d *applicationDirectory) repairRegistrationEnrollments(ctx context.Context) {
	if !d.lock(ctx) {
		return
	}
	marks := maps.Clone(d.unconfirmed)
	d.unlock()
	d.writeRegistrationEnrollments(ctx, marks)
}

// writeRegistrationEnrollments writes the enrollments of marks beside the
// self marks, only on a change. A failed write is logged and admits less
// than the self marks hold until the next self-mark write or start.
func (d *applicationDirectory) writeRegistrationEnrollments(ctx context.Context, marks map[string]selfMark) {
	next := registrationEnrollmentsOf(marks)
	raw, err := json.Marshal(next)
	changed := false
	if err == nil {
		err = registrationEnrollmentChange(ctx, filepath.Join(d.dir, registrationEnrollmentFile), registrationEnrollmentLimit, func(current []byte) ([]byte, error) {
			// Only a change of the content wakes parked chats: a missing
			// record reads as none, and a rewrite of the same enrollments
			// leaves the record as it is.
			prior := map[string]registrationEnrollment{}
			if current != nil && json.Unmarshal(current, &prior) != nil {
				prior = nil
			}
			changed = prior == nil || !maps.Equal(prior, next)
			if current != nil && !changed {
				return current, nil
			}
			return raw, nil
		})
	}
	if err != nil {
		slog.Warn("applications: registration enrollments not written", "error", err)
		return
	}
	if wake := d.enrollmentsChanged.Load(); changed && wake != nil {
		(*wake)()
	}
}

// readRegistrationEnrollments reads the registration enrollments. A missing
// record is none; a record that does not read is an error with a log line,
// so no app reads as not turned on because of it.
func (d *applicationDirectory) readRegistrationEnrollments(ctx context.Context) (map[string]registrationEnrollment, error) {
	out := map[string]registrationEnrollment{}
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(d.dir, registrationEnrollmentFile), registrationEnrollmentLimit)
	if err != nil {
		slog.Warn("applications: registration enrollments unreadable", "error", err)
		return nil, fmt.Errorf("registration enrollments unreadable: %w", err)
	}
	if raw == nil {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		slog.Warn("applications: registration enrollments invalid", "error", err)
		return nil, fmt.Errorf("registration enrollments invalid: %w", err)
	}
	return out, nil
}

// admissionMarks are the agent marks message admission reads: the
// registration enrollments. Every other self mark stays as written.
func (d *applicationDirectory) admissionMarks(ctx context.Context, marks map[string]selfMark) (map[string]selfMark, error) {
	enrolled, err := d.readRegistrationEnrollments(ctx)
	if err != nil {
		return nil, err
	}
	out := maps.Clone(marks)
	for name, m := range out {
		if m.Kind == "agent" {
			delete(out, name)
		}
	}
	for name, e := range enrolled {
		kept, ok := marks[name]
		out[name] = e.admissionMark(kept, ok)
	}
	return out, nil
}

// admissionMark is e's mark for admission. A record saved without the
// publisher takes it from kept, the self mark of the same registration.
func (e registrationEnrollment) admissionMark(kept selfMark, ok bool) selfMark {
	m := e.mark()
	if m.Publisher == "" && !m.Trusted && ok && kept.RegistrationRevision == e.RegistrationRevision {
		m.Publisher, m.Trusted = kept.Publisher, kept.Trusted
	}
	return m
}
