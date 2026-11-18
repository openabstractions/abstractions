package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	asks "github.com/openabstractions/abstraction-asks/go"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// agentHostPath resolves a declared agent_host path to its file. Tests
// replace it.
var agentHostPath = declaredHostPath

// agentHostProven reports whether the image at a moved host path carries the
// host's declared signer. Tests replace it.
var agentHostProven = proveAgentHost

// agentHostCarriedWhy is the reason recorded on a right to answer that
// followed its app's host to a new path under the same signer.
const agentHostCarriedWhy = "Kept when the app's update moved its program"

// agentHostCarried acts on an agent_host change of a carried update. The
// connection, messages, models and commands carry. Only answering questions
// waits for another signer or package family: the host declared before
// loses its right to answer for the person, and the host declared now asks
// for it with the person-only answering question at its first answering
// attempt. A path change under the same signer keeps the right to answer at
// the new path once the image there proves that signer. The receiver name
// follows the installed integration's declaration.
func (r *runtimeRights) agentHostCarried(ctx context.Context, c agentHostCarry) {
	if r == nil || r.policy == nil {
		return
	}
	switch c.change() {
	case "changed", "dropped":
		r.endHostAnswering(ctx, c)
	case "":
		r.moveHostAnswering(ctx, c)
	}
	r.followIntegrationDeclarations(ctx, c.name)
}

// hostShared reports whether a kept registration other than name
// declares program as its agent_host: its right to answer stays for that app.
func (r *runtimeRights) hostShared(ctx context.Context, name, program string) bool {
	d := r.applications
	if d == nil {
		return false
	}
	if !d.lock(ctx) {
		// Unknown: the permit stays, as for a shared host.
		return true
	}
	defer d.unlock()
	if d.v3 == nil {
		return false
	}
	for other := range d.v3.entries {
		if other == name {
			continue
		}
		host := d.keptAgentHostLocked(other)
		if host == nil || host.Program == "" {
			continue
		}
		if path, ok := agentHostPath(host.Program); ok && identity.SameSubjectProgram(path, program) {
			slog.Info("applications: the agent host keeps its right to answer; another app declares it", "app", name, "other", other, "host", program)
			return true
		}
	}
	return false
}

// hostAnswering reads the right to answer that the host declared at path
// holds, and reports its subject and whether that right is a permit.
func (r *runtimeRights) hostAnswering(name, declared string) (rwire.Subject, rwire.RuleRead, bool) {
	program, ok := agentHostPath(declared)
	if !ok {
		slog.Warn("applications: the agent host's path could not be resolved; its right to answer was not read", "app", name, "host", declared)
		return rwire.Subject{}, rwire.RuleRead{}, false
	}
	subject := rwire.Subject{Account: r.owner, Program: program}
	read := r.policy.ReadRule(subject, rights.MetaAnswerAction, rights.MetaScopeApps)
	switch read.Outcome {
	case rwire.RuleReadOutcomeUnknown:
		return subject, read, false
	case rwire.RuleReadOutcomeFound:
		return subject, read, read.Record != nil && read.Record.Rule.Permit
	}
	slog.Warn("applications: the agent host's right to answer could not be read", "app", name, "host", program, "outcome", read.Outcome.String())
	return subject, read, false
}

// endHostAnswering removes the right to answer questions that the host
// declared before c's update held, unless another app declares that host
// too. A rule that cannot be read or removed writes its cause; the
// connection carries either way.
func (r *runtimeRights) endHostAnswering(ctx context.Context, c agentHostCarry) {
	if c.before == nil || c.before.Program == "" {
		return
	}
	subject, _, permit := r.hostAnswering(c.name, c.before.Program)
	if !permit || r.hostShared(ctx, c.name, subject.Program) {
		return
	}
	if err := r.policy.Revoke(subject, rights.MetaAnswerAction, rights.MetaScopeApps); err != nil {
		slog.Warn("applications: the earlier agent host's right to answer could not be removed", "app", c.name, "host", subject.Program, "error", err)
		return
	}
	slog.Info("applications: the app's update declares another agent host; answering questions waits for the person", "app", c.name, "host", subject.Program)
}

// moveHostAnswering gives the right to answer that the host held at its
// earlier path to the same signer's host at its new path. The earlier path
// keeps its right while another app declares it.
func (r *runtimeRights) moveHostAnswering(ctx context.Context, c agentHostCarry) {
	if c.before == nil || c.after == nil || c.before.Program == "" || c.after.Program == "" || c.before.Program == c.after.Program {
		return
	}
	from, _, permit := r.hostAnswering(c.name, c.before.Program)
	if !permit {
		return
	}
	to, ok := agentHostPath(c.after.Program)
	if !ok {
		slog.Warn("applications: the moved agent host's path could not be resolved; it asks for its right to answer", "app", c.name, "host", c.after.Program)
		return
	}
	if !agentHostProven(ctx, to, c.after) {
		return
	}
	if err := r.moveAnswering(from, rwire.Subject{Account: r.owner, Program: to}, agentHostCarriedWhy, !r.hostShared(ctx, c.name, from.Program)); err != nil {
		slog.Warn("applications: the right to answer did not follow the moved agent host; it asks at its first answering attempt", "app", c.name, "from", from.Program, "to", to, "error", err)
		return
	}
	slog.Info("applications: the right to answer follows the moved agent host", "app", c.name, "from", from.Program, "to", to)
}

// moveAnswering writes from's right to answer for to, and removes from's
// when release is set. A rule to already holds stays as it is.
func (r *runtimeRights) moveAnswering(from, to rwire.Subject, why string, release bool) error {
	permit := true
	for attempt := 0; attempt < installationAttempts; attempt++ {
		existing := r.policy.ReadRule(to, rights.MetaAnswerAction, rights.MetaScopeApps)
		if existing.Outcome == rwire.RuleReadOutcomeFound || existing.Outcome == rwire.RuleReadOutcomeExpired {
			break
		}
		if existing.Outcome != rwire.RuleReadOutcomeUnknown {
			return fmt.Errorf("read %s", existing.Outcome)
		}
		edit, err := r.policy.ChangeRule(existing.Revision, to, rights.MetaAnswerAction, rights.MetaScopeApps,
			rights.RuleEdit{Permit: &permit, By: r.self(), Why: why}, func() error { return nil })
		if err != nil {
			return err
		}
		if edit.Outcome == rwire.PolicyEditOutcomeApplied {
			break
		}
		if edit.Outcome != rwire.PolicyEditOutcomeConflict {
			return fmt.Errorf("edit %s", edit.Outcome)
		}
	}
	if !release {
		return nil
	}
	return r.policy.Revoke(from, rights.MetaAnswerAction, rights.MetaScopeApps)
}

// forgetLegacyProgram ends the full-tools rules that program holds and
// withdraws the open questions it asked. The name it registered stays with
// the installed integration.
func (r *runtimeRights) forgetLegacyProgram(_ context.Context, program string) {
	if r == nil || program == "" {
		return
	}
	r.forgetFullToolsOf(program)
	if d := r.applications; d != nil {
		d.retireQuestionsOf(program)
	}
}

// retireQuestionsOf retires the open permission questions program asked.
// A question that cannot be read or retired writes its cause.
func (d *applicationDirectory) retireQuestionsOf(program string) {
	if d.agentQuestions == nil || d.agentQuestions.a == nil || d.agentQuestions.a.book == nil {
		return
	}
	book := d.agentQuestions.a.book
	records, _, err := book.ApplicationHistoryScoped()
	if err != nil {
		slog.Warn("applications: the questions of the program that gave way could not be read", "program", program, "error", err)
		return
	}
	for _, entry := range records {
		permission, ok := asks.PermissionForRecord(d.owner, entry.Record)
		if !ok || !slices.ContainsFunc(permission.Targets, func(t asks.PermissionTarget) bool { return identity.SameSubjectProgram(t.Program, program) }) {
			continue
		}
		if _, _, err := book.RetireApplicationAuthorized(entry.Record.ID, func() error { return nil }); err != nil {
			slog.Warn("applications: a question of the program that gave way stayed", "program", program, "question", entry.Record.ID, "error", err)
		}
	}
}
