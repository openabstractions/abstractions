package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rclient "github.com/openabstractions/abstraction-rights/go/client"
)

// fullToolsRemovals are the removed senders whose full-tools rules are still
// to go. A name is listed before its rules are read and leaves the list only
// when every one of them is revoked; the record survives a restart and is
// tried again at start. While a name is listed no full-tools rule for it
// counts, so a later holder of the name inherits nothing.
type fullToolsRemovals struct {
	record *appliedEffects
	mu     sync.Mutex
	names  map[string]bool
	// lost holds from a lost record until a sweep has read every
	// registration; the marker file beside the record carries it to the
	// next start. cleared ends a loss this process saw.
	lost    bool
	cleared bool
	// sweptOnce reports that a sweep has run in this process.
	sweptOnce bool
	// unread names the receiving programs whose registration the last
	// sweep could not read. Their full-tools rules are not in force.
	unread map[string]bool
	// changed is told when the first sweep of this process has run.
	changed func()
}

// onSwept sets the function told when the first sweep has run.
func (f *fullToolsRemovals) onSwept(changed func()) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.changed = changed
	f.mu.Unlock()
}

// newFullToolsRemovals opens the removals record at path. A record found
// unreadable is noted for the next start before it is set aside.
func newFullToolsRemovals(path string, report func(error)) *fullToolsRemovals {
	f := &fullToolsRemovals{record: &appliedEffects{path: path, report: report, keepAll: true}}
	f.record.beforeSetAside = f.noteLoss
	return f
}

// noteLoss writes the sweep note. A note that cannot be written leaves the
// loss held in this run only.
func (f *fullToolsRemovals) noteLoss() {
	f.mu.Lock()
	f.lost = true
	f.mu.Unlock()
	if err := cas.ChangeLimit(f.sweepMarker(), sweepNoteLimit, func([]byte) ([]byte, error) { return []byte("lost\n"), nil }); err != nil {
		slog.Warn("applications: the unfinished full-tools sweep could not be noted for the next start; the loss holds in this run", "error", err)
	}
}

// sweepNoteLimit bounds the sweep note.
const sweepNoteLimit = 64

// statSweepNote reads the sweep note's presence.
var statSweepNote = os.Stat

// sweepMarker is the file that says a lost record's sweep is unfinished.
func (f *fullToolsRemovals) sweepMarker() string {
	return f.record.path + ".sweep"
}

func (f *fullToolsRemovals) load() {
	if f == nil {
		return
	}
	var listed []string
	if err := f.record.change(func(ids []string) []string { listed = slices.Clone(ids); return ids }); err != nil {
		slog.Warn("applications: the pending full-tools removals could not be read", "error", err)
	}
	f.record.mu.Lock()
	setAside := f.record.setAsideSeen
	f.record.mu.Unlock()
	_, statErr := statSweepNote(f.sweepMarker())
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		slog.Warn("applications: the full-tools sweep note could not be read; the loss holds", "error", statErr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost = f.lost || setAside || !errors.Is(statErr, fs.ErrNotExist)
	if f.names == nil {
		f.names = map[string]bool{}
	}
	for _, name := range listed {
		f.names[name] = true
	}
}

func (f *fullToolsRemovals) pending(name string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.names[name]
}

func (f *fullToolsRemovals) listed() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for name := range f.names {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (f *fullToolsRemovals) mark(name string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.names == nil {
		f.names = map[string]bool{}
	}
	f.names[name] = true
	f.mu.Unlock()
	if err := f.record.add(name); err != nil {
		slog.Warn("applications: the full-tools removal could not be recorded; it is kept until this runtime ends", "app", name, "error", err)
	}
}

func (f *fullToolsRemovals) done(name string) {
	if f == nil {
		return
	}
	if err := f.record.remove(name); err != nil {
		slog.Warn("applications: the finished full-tools removal could not be unrecorded; it runs again at start", "app", name, "error", err)
	}
	f.mu.Lock()
	delete(f.names, name)
	f.mu.Unlock()
}

// fullToolsRemovalPending reports a removed sender whose full-tools rules are
// not all gone yet; its rules count for nothing until they are.
func (r *runtimeRights) fullToolsRemovalPending(name string) bool {
	return r != nil && r.fullTools.pending(name)
}

// forgetFullToolsFrom removes every full-tools rule that names the removed
// sender name, for all its chats or one: a later app could take the name.
// The name stays listed until every rule is revoked.
func (r *runtimeRights) forgetFullToolsFrom(name string) {
	if r == nil {
		return
	}
	r.fullTools.mark(name)
	r.withdrawFullToolsQuestions(func(_, resource string) bool {
		sender, _, ok := grants.MessageFullToolsResource(resource)
		return ok && sender == name || resource == "app:"+name
	})
	if r.policy == nil {
		return
	}
	snapshot, err := r.policy.RevokingSnapshot()
	if err != nil {
		slog.Warn("applications: the removed app's full-tools rules could not be read; tried again later", "app", name, "error", err)
		return
	}
	failed := false
	match := func(_ rwire.Subject, action, resource string) bool {
		sender, _, chat := grants.MessageFullToolsResource(resource)
		return action == grants.ApplicationMessageFullToolsAction && (chat && sender == name || resource == "app:"+name) ||
			action == grants.ApplicationMessageInterruptAction && resource == "app:"+name
	}
	for _, rule := range snapshot.Rules {
		if !match(rule.Subject, rule.Action, rule.Resource) {
			continue
		}
		if err := revokeFullToolsRule(r, rule.Subject, rule.Action, rule.Resource); err != nil {
			failed = true
			slog.Warn("applications: a full-tools rule of the removed app could not be removed; tried again later", "app", name, "resource", rule.Resource, "error", err)
		}
	}
	// An Allow that passed its check before the mark may land after the
	// first read: the removal stays listed while any matching rule stands.
	failed = failed || r.fullToolsRemain(match)
	if !failed {
		r.fullTools.done(name)
	}
}

// retryFullToolsRemovals tries every listed removal again.
func (r *runtimeRights) retryFullToolsRemovals() {
	if r == nil {
		return
	}
	for _, name := range r.fullTools.listed() {
		if account, sender, chat, ok := retiredChatEntry(name); ok {
			r.forgetFullToolsChat(account, sender, chat)
			continue
		}
		if program, ok := strings.CutPrefix(name, removedReceiverPrefix); ok {
			r.forgetFullToolsOf(program)
			continue
		}
		r.forgetFullToolsFrom(name)
	}
}

// A retired chat is listed among the removals as one entry whose fields are
// joined by the unit separator, which no account, app or chat name holds.
const retiredChatPrefix = "chat\x1f"

// A removed receiving app is listed by its program.
const removedReceiverPrefix = "receiver\x1f"

func retiredChatName(account, sender, chat string) string {
	return retiredChatPrefix + account + "\x1f" + sender + "\x1f" + chat
}

func retiredChatEntry(entry string) (account, sender, chat string, ok bool) {
	rest, ok := strings.CutPrefix(entry, retiredChatPrefix)
	if !ok {
		return "", "", "", false
	}
	fields := strings.Split(rest, "\x1f")
	if len(fields) != 3 {
		return "", "", "", false
	}
	return fields[0], fields[1], fields[2], true
}

// fullToolsPendingFor reports whether resource names a removed sender or a
// retired chat whose full-tools rules are still being removed.
func (r *runtimeRights) fullToolsPendingFor(account, resource string) bool {
	if r == nil || r.fullTools == nil {
		return false
	}
	if sender, chat, ok := grants.MessageFullToolsResource(resource); ok {
		return r.fullTools.pending(sender) || r.fullTools.pending(retiredChatName(account, sender, chat))
	}
	sender, ok := strings.CutPrefix(resource, "app:")
	return ok && r.fullTools.pending(sender)
}

// revokeFullToolsRule revokes one full-tools rule; a test replaces it.
var revokeFullToolsRule = func(r *runtimeRights, subject rwire.Subject, action, resource string) error {
	if err := r.policy.Revoke(subject, action, resource); err != nil {
		return err
	}
	slog.Info("applications: full-tools rule revoked with its removed app or chat", "program", subject.Program, "resource", resource)
	return nil
}

// forgetFullToolsChat removes the full-tools rules of account on the retired
// chat of sender. The retirement is recorded first and stays listed until
// every rule is revoked; the start retries it. A chat that only closed or
// went idle keeps its rules.
func (r *runtimeRights) forgetFullToolsChat(account, sender, retired string) {
	if r == nil {
		return
	}
	entry := retiredChatName(account, sender, retired)
	r.fullTools.mark(entry)
	if r.policy == nil {
		return
	}
	snapshot, err := r.policy.RevokingSnapshot()
	if err != nil {
		slog.Warn("messages: the retired chat's full-tools rules could not be read; tried again at start", "app", sender, "error", err)
		return
	}
	failed := false
	match := func(subject rwire.Subject, action, resource string) bool {
		name, chat, ok := grants.MessageFullToolsResource(resource)
		return action == grants.ApplicationMessageFullToolsAction && ok && name == sender && chat == retired && subject.Account == account
	}
	for _, rule := range snapshot.Rules {
		if !match(rule.Subject, rule.Action, rule.Resource) {
			continue
		}
		if err := revokeFullToolsRule(r, rule.Subject, rule.Action, rule.Resource); err != nil {
			failed = true
			slog.Warn("messages: a full-tools rule of the retired chat could not be removed; tried again at start", "app", sender, "resource", rule.Resource, "error", err)
		}
	}
	// An Allow that passed its check before the mark may land after the
	// first read: the removal stays listed while any matching rule stands.
	failed = failed || r.fullToolsRemain(match)
	if !failed {
		r.fullTools.done(entry)
	}
}

// forgetFullToolsOf removes every full-tools rule the removed receiving
// program holds, from any sender: its permission ends with the app. The
// removal stays listed until every rule is revoked; the start retries it.
func (r *runtimeRights) forgetFullToolsOf(program string) {
	if r == nil || program == "" {
		return
	}
	entry := removedReceiverPrefix + program
	r.fullTools.mark(entry)
	r.withdrawFullToolsQuestions(func(subject, _ string) bool { return identity.SameSubjectProgram(subject, program) })
	if r.policy == nil {
		return
	}
	snapshot, err := r.policy.RevokingSnapshot()
	if err != nil {
		slog.Warn("applications: the removed app's full-tools rules could not be read; tried again at start", "program", program, "error", err)
		return
	}
	failed := false
	match := func(subject rwire.Subject, action, _ string) bool {
		return (action == grants.ApplicationMessageFullToolsAction || action == grants.ApplicationMessageInterruptAction) && subject.Account == r.owner && identity.SameSubjectProgram(subject.Program, program)
	}
	for _, rule := range snapshot.Rules {
		if !match(rule.Subject, rule.Action, rule.Resource) {
			continue
		}
		if err := revokeFullToolsRule(r, rule.Subject, rule.Action, rule.Resource); err != nil {
			failed = true
			slog.Warn("applications: a full-tools rule of the removed app could not be removed; tried again at start", "program", program, "resource", rule.Resource, "error", err)
		}
	}
	// An Allow that passed its check before the mark may land after the
	// first read: the removal stays listed while any matching rule stands.
	failed = failed || r.fullToolsRemain(match)
	if !failed {
		r.fullTools.done(entry)
	}
}

var errFullToolsSenderGone = errors.New("rights: the full-tools sender is no longer registered")

// fullToolsSendersPresent refuses an Allow whose full-tools rule names a
// sender that is removed or being removed: the answer may arrive after the
// removal swept its rules, and a later app could take the name. A sender is
// present while it is registered.
func (r *runtimeRights) fullToolsSendersPresent(rules []rclient.PolicyRule) error {
	for _, rule := range rules {
		if rule.Action != grants.ApplicationMessageFullToolsAction {
			continue
		}
		sender, _, ok := grants.MessageFullToolsResource(rule.Resource)
		if !ok {
			sender, ok = strings.CutPrefix(rule.Resource, "app:")
		}
		if !ok || r.fullToolsPendingFor(rule.Subject.Account, rule.Resource) {
			return errFullToolsSenderGone
		}
		if r.fullToolsSenderRegistered != nil && !r.fullToolsSenderRegistered(sender) {
			return errFullToolsSenderGone
		}
	}
	return nil
}

func (r *runtimeRights) withdrawFullToolsQuestions(match func(subject, resource string) bool) {
	if r.fullToolsQuestions != nil {
		r.fullToolsQuestions(match)
	}
}

// recordLost reports that a pending removals record was found unreadable and
// set aside, and no sweep has yet read every registration since.
func (f *fullToolsRemovals) recordLost() bool {
	if f == nil || f.record == nil {
		return false
	}
	f.record.mu.Lock()
	setAside := f.record.setAsideSeen
	f.record.mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lost || setAside && !f.cleared
}

// swept records a sweep's unread programs. A sweep that read every
// registration ends the loss.
func (f *fullToolsRemovals) swept(unread map[string]bool) {
	f.mu.Lock()
	changed := f.changed
	if f.sweptOnce {
		changed = nil
	}
	defer func() {
		f.mu.Unlock()
		if changed != nil {
			// Decisions that waited for the rules are made again.
			changed()
		}
	}()
	f.unread = unread
	f.sweptOnce = true
	if len(unread) > 0 {
		return
	}
	f.lost, f.cleared = false, true
	if err := os.Remove(f.sweepMarker()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("applications: the finished full-tools sweep could not clear its note", "error", err)
	}
}

// sweepPending reports that a loss holds and no sweep has run in this
// process.
func (f *fullToolsRemovals) sweepPending() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lost && !f.sweptOnce
}

// fullToolsReady reports whether the full-tools rules can be read. While a
// lost record's sweep is pending it asks for the sweep on ctx first.
func (r *runtimeRights) fullToolsReady(ctx context.Context) bool {
	if !r.fullTools.sweepPending() {
		return true
	}
	if r.fullToolsSweep != nil {
		r.fullToolsSweep(ctx)
	}
	return !r.fullTools.sweepPending()
}

// unreadProgram reports whether the last sweep could not read program's
// registration. While a loss holds and no sweep has run, every program
// counts as unread.
func (f *fullToolsRemovals) unreadProgram(program string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost && !f.sweptOnce {
		return true
	}
	for unread := range f.unread {
		if identity.SameSubjectProgram(unread, program) {
			return true
		}
	}
	return false
}

// sweepUnregisteredFullTools removes every full-tools rule that names a
// sender no longer registered. It stands in for a lost removals record. A
// receiving app whose registration could not be read on ctx keeps its rules,
// which are not in force, and the loss stays until a sweep reads it.
func (r *runtimeRights) sweepUnregisteredFullTools(ctx context.Context) {
	if r == nil || r.policy == nil || r.fullToolsSenderRegistered == nil {
		return
	}
	snapshot, err := r.policy.RevokingSnapshot()
	if err != nil {
		slog.Warn("applications: the full-tools rules could not be read after the removals record was lost", "error", err)
		return
	}
	senders := map[string]bool{}
	receivers := map[string]bool{}
	unread := map[string]bool{}
	live := map[string]bool{}
	for _, rule := range snapshot.Rules {
		if rule.Action == grants.ApplicationReceiveAction && rule.Permit {
			live[rule.Subject.Program] = true
		}
	}
	for _, rule := range snapshot.Rules {
		if rule.Action != grants.ApplicationMessageFullToolsAction {
			continue
		}
		sender, _, ok := grants.MessageFullToolsResource(rule.Resource)
		if !ok {
			sender, ok = strings.CutPrefix(rule.Resource, "app:")
		}
		if ok && !r.fullToolsSenderRegistered(sender) {
			senders[sender] = true
		}
		program := rule.Subject.Program
		if r.fullToolsProgramRegistered == nil || !filepath.IsAbs(program) || receiving(live, program) {
			continue
		}
		registered, err := r.fullToolsProgramRegistered(ctx, program)
		if err != nil {
			slog.Warn("applications: a receiving app's full-tools rules stay out of force; its registration could not be read", "program", program, "error", err)
			unread[program] = true
			continue
		}
		if !registered {
			receivers[program] = true
		}
	}
	for sender := range senders {
		r.forgetFullToolsFrom(sender)
	}
	for program := range receivers {
		r.forgetFullToolsOf(program)
	}
	r.fullTools.swept(unread)
}

// receiving reports whether program holds a receive permit in live.
func receiving(live map[string]bool, program string) bool {
	for holder := range live {
		if identity.SameSubjectProgram(holder, program) {
			return true
		}
	}
	return false
}

// fullToolsRemain reads the rules again and reports whether any matches.
// An unreadable policy counts as remaining.
func (r *runtimeRights) fullToolsRemain(match func(subject rwire.Subject, action, resource string) bool) bool {
	snapshot, err := r.policy.RevokingSnapshot()
	if err != nil {
		return true
	}
	return slices.ContainsFunc(snapshot.Rules, func(rule rclient.PolicyRule) bool { return match(rule.Subject, rule.Action, rule.Resource) })
}

// receiverRemovalPending reports whether a listed receiver removal names
// program by its path name, in any case. It reads only memory.
func (r *runtimeRights) receiverRemovalPending(program string) bool {
	program = identity.NormalizeSubjectProgram(program)
	for _, name := range r.fullTools.listed() {
		if listed, ok := strings.CutPrefix(name, removedReceiverPrefix); ok && identity.SamePathName(identity.NormalizeSubjectProgram(listed), program) {
			return true
		}
	}
	return false
}
