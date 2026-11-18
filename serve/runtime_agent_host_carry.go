package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	asks "github.com/openabstractions/abstraction-asks/go"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// agentHostPath resolves a declared agent_host path to its file. Tests
// replace it.
var agentHostPath = declaredHostPath

// agentHostProven reports whether the image at a moved host path carries the
// host's declared signer. Tests replace it.
var agentHostProven = proveAgentHost

// agentHostPresent reports whether a file is at path. Tests replace it.
var agentHostPresent = func(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// hostRuntimeSigned reports whether the file at path carries the runtime's
// own signer. Tests replace it.
var hostRuntimeSigned = product.SameSigner

// hostApplicationName is the name a helper image registers as, read from its
// file name, and the helper's base name. On systems that publish versioned
// helper images the name carries the version. Both are "" for a file that
// is no helper. Tests replace it.
var hostApplicationName = func(leaf string) (name, base string) {
	name = nativecli.AgentApplicationName(leaf)
	return name, nativecli.AgentApplicationBase(name)
}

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
	// The registration has committed: its carry runs to the end on the
	// runtime's lifetime, which ends at shutdown.
	carry := context.WithoutCancel(ctx)
	if d := r.applications; d != nil && d.pendingLife != nil {
		carry = d.pendingLife
	}
	switch c.change() {
	case "changed", "dropped":
		r.endHostAnswering(carry, c)
	case "":
		r.moveHostAnswering(carry, c)
	}
	r.followIntegrationDeclarations(carry, c.name)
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
func (r *runtimeRights) hostAnswering(ctx context.Context, name, declared string) (rwire.Subject, rwire.RuleRead, bool) {
	program, ok := agentHostPath(declared)
	if !ok {
		slog.Warn("applications: the agent host's path could not be resolved; its right to answer was not read", "app", name, "host", declared)
		return rwire.Subject{}, rwire.RuleRead{}, false
	}
	subject := rwire.Subject{Account: r.owner, Program: program}
	read := r.policy.ReadRuleContext(ctx, subject, rights.MetaAnswerAction, rights.MetaScopeApps)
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
	subject, _, permit := r.hostAnswering(ctx, c.name, c.before.Program)
	if !permit || r.hostShared(ctx, c.name, subject.Program) {
		return
	}
	if err := r.policy.RevokeContext(ctx, subject, rights.MetaAnswerAction, rights.MetaScopeApps); err != nil {
		slog.Warn("applications: the earlier agent host's right to answer could not be removed", "app", c.name, "host", subject.Program, "error", err)
		return
	}
	slog.Info("applications: the app's update declares another agent host; answering questions waits for the person", "app", c.name, "host", subject.Program)
}

// moveHostAnswering gives the right to answer that the host held at its
// earlier path to the same signer's host at its new path. The earlier path
// keeps its right while another app declares it. Rules that name the host's
// earlier path carry to the new path also when it held no right to answer.
func (r *runtimeRights) moveHostAnswering(ctx context.Context, c agentHostCarry) {
	if c.before == nil || c.after == nil || c.before.Program == "" || c.after.Program == "" || c.before.Program == c.after.Program {
		return
	}
	from, _, permit := r.hostAnswering(ctx, c.name, c.before.Program)
	if from.Program == "" {
		return
	}
	to, ok := agentHostPath(c.after.Program)
	if !ok {
		slog.Warn("applications: the moved agent host's path could not be resolved; it asks for its right to answer", "app", c.name, "host", c.after.Program)
		return
	}
	shared := r.hostShared(ctx, c.name, from.Program)
	proven := agentHostProven(ctx, to, c.after) && r.earlierHostProven(ctx, c, from.Program) && !shared
	r.carryHostTargetRules(ctx, c.name, from.Program, to, proven)
	if !permit || !proven {
		return
	}
	if err := r.moveAnswering(ctx, from, rwire.Subject{Account: r.owner, Program: to}, agentHostCarriedWhy, true); err != nil {
		slog.Warn("applications: the right to answer did not follow the moved agent host; it asks at its first answering attempt", "app", c.name, "from", from.Program, "to", to, "error", err)
		return
	}
	slog.Info("applications: the right to answer follows the moved agent host", "app", c.name, "from", from.Program, "to", to)
}

// earlierHostProven reports whether the host file at from, when it is still
// there, carries the signer the app declared before its update. A file that
// is gone or no longer resolves was replaced by the update.
func (r *runtimeRights) earlierHostProven(ctx context.Context, c agentHostCarry, from string) bool {
	if !agentHostPresent(from) {
		return true
	}
	return agentHostProven(ctx, from, c.before)
}

// carryHostTargetRules gives every rule that names the host at from as its
// resource the same answer for the host at to. A No always carries, so a
// person who refused is never asked again. An Allow carries only when
// proven: both files carry the declared signer and no other app declares
// the earlier file. A resource names the host by its path, or as "app:" and
// the name the helper at from registers as, when the helper at to registers
// under another name of the same helper and carries the runtime's own
// signer. Only a resource that names from exactly carries. A proven carry
// takes the person's Allow on from back in the same save that writes it on
// to, so a decision made in between is never lost; a No on from stays, and
// an unproven carry leaves every rule on from. A rule already held on to
// stays as it is.
func (r *runtimeRights) carryHostTargetRules(ctx context.Context, name, from, to string, proven bool) {
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		slog.Warn("applications: the rules that name the moved agent host could not be read; they ask again at the new path", "app", name, "from", from, "error", err)
		return
	}
	fromApp, toApp := hostApplicationNames(from, to)
	if fromApp != "" && !hostRuntimeSigned(to) {
		fromApp, toApp = "", ""
	}
	var carries []rights.RuleCarry
	for _, rule := range snapshot.Rules {
		next, ok := retargetProgramResource(rule.Resource, from, to)
		if !ok && fromApp != "" && rule.Resource == fromApp {
			next, ok = toApp, true
		}
		if !ok || rights.IsMetaRule(rule.Action, next) || !rights.ValidDecisionQuery(rule.Action, next) {
			continue
		}
		carry := rights.RuleCarry{Subject: rule.Subject, Action: rule.Action, To: next, Blocks: []string{rule.Resource}}
		if proven {
			carry.Permits, carry.ReleasePermit = []string{rule.Resource}, true
		}
		carries = append(carries, carry)
	}
	if len(carries) == 0 {
		return
	}
	written, err := r.policy.CarryRules(ctx, carries, rights.RuleEdit{By: r.self(), Why: agentHostCarriedWhy}, ctx.Err)
	if err != nil {
		slog.Warn("applications: the rules that name the moved agent host did not follow it; they ask again at the new path", "app", name, "from", from, "to", to, "error", err)
		return
	}
	slog.Info("applications: the rules that name the agent host follow it", "app", name, "from", from, "to", to, "carried", len(written))
}

// hostApplicationNames are the "app:" resources of the helpers at from and
// to when both are generations of one helper under different names, or "".
func hostApplicationNames(from, to string) (string, string) {
	before, base := hostApplicationName(filepath.Base(from))
	after, next := hostApplicationName(filepath.Base(to))
	if before == "" || after == "" || before == after || base == "" || base != next {
		return "", ""
	}
	return "app:" + before, "app:" + after
}

// moveAnswering writes from's right to answer for to, and removes from's
// when release is set. A rule to already holds stays as it is.
func (r *runtimeRights) moveAnswering(ctx context.Context, from, to rwire.Subject, why string, release bool) error {
	permit := true
	for attempt := 0; attempt < installationAttempts; attempt++ {
		existing := r.policy.ReadRuleContext(ctx, to, rights.MetaAnswerAction, rights.MetaScopeApps)
		if existing.Outcome == rwire.RuleReadOutcomeFound || existing.Outcome == rwire.RuleReadOutcomeExpired {
			break
		}
		if existing.Outcome != rwire.RuleReadOutcomeUnknown {
			return fmt.Errorf("read %s", existing.Outcome)
		}
		edit, err := r.policy.ChangeRuleContext(ctx, existing.Revision, to, rights.MetaAnswerAction, rights.MetaScopeApps,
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
	return r.policy.RevokeContext(ctx, from, rights.MetaAnswerAction, rights.MetaScopeApps)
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
