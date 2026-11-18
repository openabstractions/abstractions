package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pressConnectWhy records a receiver name the person's Connect in the Panel
// granted to a registration that waited for the person's answer.
const pressConnectWhy = "Connected in the Panel"

// revision names p on the Apps page: Connect and RemoveForPerson take it for
// the app's row while p waits for the person's answer. It binds the
// program, the name and the manifest digest p proved.
func (p *pendingNameRegistration) revision() string {
	sum := sha256.Sum256([]byte(identity.NormalizeSubjectProgram(p.source.Program) + "\x00" + p.name + "\x00" + p.digest + "\x00" + p.source.FileKey))
	return hex.EncodeToString(sum[:12])
}

// list returns the held requests.
func (s *pendingNames) list() []*pendingNameRegistration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*pendingNameRegistration, 0, len(s.held))
	for _, p := range s.held {
		out = append(out, p)
	}
	return out
}

// byRevision returns the request held for name whose revision is revision,
// or nil.
func (s *pendingNames) byRevision(name, revision string) *pendingNameRegistration {
	if revision == "" {
		return nil
	}
	for _, p := range s.list() {
		if p.name == name && p.revision() == revision {
			return p
		}
	}
	return nil
}

// heldConnectionRows lists each registration that waits for the person's
// answer and has no registered entry yet, as Not turned on yet with the
// held request's revision. The caller holds d.mu.
func (d *applicationDirectory) heldConnectionRows() []applications.ApplicationConnection {
	var rows []applications.ApplicationConnection
	seen := map[string]bool{}
	for _, p := range d.pending.list() {
		if _, registered := d.v3.entries[p.name]; registered || seen[p.name] {
			continue
		}
		seen[p.name] = true
		title := p.title
		if title == "" {
			title = p.name
		}
		rows = append(rows, applications.ApplicationConnection{Application: p.name, Title: title,
			State: applications.ConnectionStateNotTurnedOn, Revision: p.revision()})
	}
	return rows
}

type pressAnswerKey struct{}

type pressAnswer struct{ program, name string }

// withPressAnswer marks ctx as the person's Connect press for one app and
// its program: the name question of that app and program is answered by
// the press.
func withPressAnswer(ctx context.Context, program, name string) context.Context {
	return context.WithValue(ctx, pressAnswerKey{}, pressAnswer{program: identity.NormalizeSubjectProgram(program), name: name})
}

// pressAnswers reports whether ctx is the person's Connect press for name
// and program.
func pressAnswers(ctx context.Context, program, name string) bool {
	pressed, _ := ctx.Value(pressAnswerKey{}).(pressAnswer)
	return pressed.program != "" && pressed.name == name && identity.SameSubjectProgram(pressed.program, program)
}

// connectHeld applies the registration p holds as the person's press: the
// press is the answer to its name, so the name permit is written and the
// registration goes ahead through the checks a fresh call meets. It returns
// the registered revision, or a Connect result when it did not apply.
func (h *applicationsHost) connectHeld(ctx context.Context, p *pendingNameRegistration, authorize func() error) (string, *applications.ConnectResult) {
	d := h.directory
	if authorize == nil || authorize() != nil {
		return "", &applications.ConnectResult{Outcome: applications.ConnectOutcomeForbidden, Reason: "caller"}
	}
	if !d.pending.take(p) {
		return "", &applications.ConnectResult{Outcome: applications.ConnectOutcomeConflict, Reason: "revision"}
	}
	defer d.pending.applied(p)
	defer d.connections.wake()
	out := d.applyNamePending(withPressAnswer(ctx, p.asked.Program, p.name), p)
	if out.Outcome.String() != "applied" {
		slog.Info("applications: the held registration did not apply on Connect", "app", p.name, "program", p.program, "outcome", out.Outcome.String(), "reason", out.Reason)
		outcome := applications.ConnectOutcomeUnavailable
		switch out.Reason {
		case "name":
			if d.nameHeldByAnother(ctx, p) {
				outcome = applications.ConnectOutcomeConflict
			} else {
				outcome = applications.ConnectOutcomeForbidden
			}
		case "revision", "changed":
			outcome = applications.ConnectOutcomeConflict
		}
		return "", &applications.ConnectResult{Outcome: outcome, Reason: out.Reason}
	}
	revision, ok := d.registeredRevisions(ctx)[p.name]
	if !ok {
		return "", &applications.ConnectResult{Outcome: applications.ConnectOutcomeUnavailable, Reason: "registration"}
	}
	return revision, nil
}

// nameHeldByAnother reports whether another program holds p's name.
func (d *applicationDirectory) nameHeldByAnother(ctx context.Context, p *pendingNameRegistration) bool {
	if d.connectRules == nil || d.connectRules.policy == nil {
		return false
	}
	holder, held, err := d.connectRules.policy.ExclusiveHolder(ctx, p.asked.Account, grants.ApplicationReceiveAction, "app:"+p.name)
	return err == nil && held && !identity.SameSubjectProgram(holder.Program, p.asked.Program)
}

// removeHeldForPerson is RemoveForPerson on a registration that waits for
// the person's answer: the held request goes and a removal record for its
// name and program is written. ok is false when no request with that
// revision is held.
func (d *applicationDirectory) removeHeldForPerson(ctx context.Context, request applications.ChangeRequest) (applications.Change, bool) {
	p := d.pending.byRevision(request.Application, request.ExpectedRevision)
	if p == nil {
		return applications.Change{}, false
	}
	if !d.pending.take(p) {
		return applications.Change{Outcome: applications.OutcomeConflict, Reason: "revision"}, true
	}
	defer d.pending.applied(p)
	p.superseded.Store(true)
	defer d.connections.wake()
	if d.v3 == nil {
		return applications.Change{Outcome: applications.OutcomeUnavailable, Reason: "registration"}, true
	}
	removal := applicationRemoval{Application: p.name, Title: p.name, Program: identity.NormalizeSubjectProgram(p.source.Program),
		FileKey: p.source.FileKey, Image: p.image, Revision: p.revision(), RemovedAt: time.Now().UTC()}
	if err := d.v3.recordRemoval(ctx, removal); err != nil {
		slog.Warn("applications: the removal of a waiting app could not be recorded", "app", p.name, "error", err)
		return applications.Change{Outcome: applications.OutcomeUnavailable, Reason: "persistence"}, true
	}
	slog.Info("applications: the person removed an app that waited for its answer", "app", p.name, "program", p.program)
	return applications.Change{Outcome: applications.OutcomeApplied, Revision: request.ExpectedRevision}, true
}

// answerConnectByPress answers every open connect question of program as
// the operator's keep: the person's Connect in the Panel is that answer.
// authorize runs before each answer, outside the Book's edit lock, because a
// check may read the Book, as the carried out Allow of another connect
// question does. Each record is checked again under the lock.
func (a *runtimeAsks) answerConnectByPress(program, name string, authorize func() error) {
	if a == nil || a.book == nil || program == "" || name == "" || authorize == nil {
		return
	}
	about := selfRegisteredSlot(identity.NormalizeSubjectProgram(program))
	slot := selfRegisteredSlot(name)
	for _, record := range a.book.List(true) {
		if record.Key != asks.ConnectKey || !record.Pending() || !identity.SameSubjectProgram(record.About, about) || record.Content == nil || record.Content.Slots["name"] != slot {
			continue
		}
		if err := authorize(); err != nil {
			slog.Info("asks: the press left a connect question open", "question", record.ID, "error", err)
			continue
		}
		_, outcome, err := a.book.AnswerApplicationScopedAuthorized(record.ID, "keep", func(current asks.Record, _ string) error {
			if current.Key != asks.ConnectKey || !current.Pending() || !identity.SameSubjectProgram(current.About, about) || current.Content == nil || current.Content.Slots["name"] != slot {
				return errors.New("asks: the connect question changed before the press answered it")
			}
			return nil
		})
		if err != nil || outcome != "answered" {
			slog.Info("asks: the press left a connect question open", "question", record.ID, "outcome", outcome, "error", err)
		}
	}
}

// grantPressName writes the name permit the person's press answered.
func (r *runtimeRights) grantPressName(subject rwire.Subject, name string) error {
	return r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:" + name}, pressConnectWhy)
}
