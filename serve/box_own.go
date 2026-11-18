package main

import (
	"context"
	"errors"
	"log"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// boxRetainScopeKey marks the native box subject a receiving owner verified.
type boxRetainScopeKey struct{}

// boxOwnProven is app's trusted input to the compiled box-own decision. Only
// a native listener sets the marker, after checking the held job root and
// the app's current kept image.
func boxOwnProven(app string) func(context.Context, rights.Subject) bool {
	return func(ctx context.Context, subject rights.Subject) bool {
		scope, ok := ctx.Value(boxRetainScopeKey{}).(rights.Subject)
		got, workspace, parsed := identity.ParseBoxSubject(subject.Program)
		return ok && scope == subject && subject.Account != "" && parsed && workspace != "" && got == app
	}
}

// boxOwnState is the set of box applications whose boxes keep their own
// chats. live is read by every proof call; mu orders the refreshes, so two
// changes at once end with the state of the last commit. proven holds, per
// member, the registration revision its declaration was proven at; guarded
// by mu.
type boxOwnState struct {
	mu     sync.Mutex
	live   atomic.Pointer[map[string]bool]
	proven map[string]string
}

func (s *boxOwnState) has(app string) bool {
	live := s.live.Load()
	return live != nil && (*live)[app]
}

// errBoxOwnUnread is a declaration that could not be read this time.
var errBoxOwnUnread = errors.New("rights: the declaration could not be read")

// configureBoxOwn gives each kept declaration with both a box and an agent
// section its compiled box-own default, with that app's own proof. It runs
// once the directory has read its kept declarations and before revision
// decisions start; refreshBoxOwn keeps the set current after that.
func (r *runtimeRights) configureBoxOwn(ctx context.Context, d *applicationDirectory) error {
	if !r.boxOwnApplies(d) {
		return nil
	}
	r.refreshBoxOwn(ctx, d)
	return nil
}

func (r *runtimeRights) boxOwnApplies(d *applicationDirectory) bool {
	return r != nil && r.policy != nil && !r.policyOutage && d != nil && runtime.GOOS == "windows"
}

// refreshBoxOwnFor refreshes box-own for a commit when app is empty, and
// for app's refused box only while app is off the list.
func (r *runtimeRights) refreshBoxOwnFor(ctx context.Context, d *applicationDirectory, app string) bool {
	if app != "" && r.boxOwn.has(app) {
		return false
	}
	return r.refreshBoxOwn(ctx, d)
}

// refreshBoxOwn sets box-own to the kept declarations as they stand and
// reports whether the set changed. An app leaves when it is turned off,
// removed or declares no longer both a box and an agent section, or when
// its declaration's proof completes with a refusal; leaving reads no
// signature and finishes even when ctx has ended. An app joins, or stays
// across a changed registration, when its enabled declaration carries both
// sections and is proven within ctx. A declaration that could not be read
// keeps the app's current membership.
func (r *runtimeRights) refreshBoxOwn(ctx context.Context, d *applicationDirectory) bool {
	if !r.boxOwnApplies(d) {
		return false
	}
	r.boxOwn.mu.Lock()
	defer r.boxOwn.mu.Unlock()
	if r.boxOwn.proven == nil {
		r.boxOwn.proven = map[string]string{}
	}
	readings, ok := d.boxOwnReadings(context.WithoutCancel(ctx))
	if !ok {
		log.Printf("rights: the kept box declarations did not read, so the boxes that keep their own chats stay as they are")
		return false
	}
	current := r.policy.BoxOwnApplications()
	kept := map[string]bool{}
	var prove []string
	for _, app := range current {
		reading, present := readings[app]
		switch {
		case !present || reading.readable && !reading.declares:
		case !reading.readable:
			log.Printf("rights: the declaration of %s did not read, so whether its boxes keep their own chats stays as it is", app)
			kept[app] = true
		case r.boxOwn.proven[app] == reading.revision:
			kept[app] = true
		default:
			prove = append(prove, app)
		}
	}
	for app, reading := range readings {
		if reading.readable && reading.declares && !slices.Contains(current, app) {
			prove = append(prove, app)
		}
	}
	changed := false
	// The losses apply before any proof runs.
	if lost := slices.Sorted(maps.Keys(kept)); len(lost) != len(current) {
		changed = r.applyBoxOwn(append(lost, slices.DeleteFunc(slices.Clone(prove), func(app string) bool { return !slices.Contains(current, app) })...))
		current = r.policy.BoxOwnApplications()
	}
	slices.Sort(prove)
	next := slices.Clone(current)
	for _, app := range prove {
		err := d.boxOwnProve(ctx, app)
		member := slices.Contains(current, app)
		switch {
		case err == nil:
			r.boxOwn.proven[app] = readings[app].revision
			if !member {
				next = append(next, app)
			}
		case boxOwnUnread(ctx, err):
			log.Printf("rights: the declaration of %s did not read, so whether its boxes keep their own chats stays as it is: %v", app, err)
		default:
			log.Printf("rights: the declaration of %s is not trusted, so its boxes do not keep their own chats: %v", app, err)
			next = slices.DeleteFunc(next, func(a string) bool { return a == app })
		}
	}
	for app := range r.boxOwn.proven {
		if !slices.Contains(next, app) {
			delete(r.boxOwn.proven, app)
		}
	}
	return r.applyBoxOwn(next) || changed
}

// applyBoxOwn sets the list to apps when it differs, reporting a change.
func (r *runtimeRights) applyBoxOwn(apps []string) bool {
	apps = slices.Compact(slices.Sorted(slices.Values(apps)))
	if slices.Equal(apps, r.policy.BoxOwnApplications()) {
		return false
	}
	if err := r.configureBoxOwnApps(apps); err != nil {
		log.Printf("rights: the boxes that keep their own chats could not change to %q; the next change tries again: %v", apps, err)
	}
	return true
}

// boxOwnUnread tells a declaration that could not be read, which keeps its
// membership, from a completed refusal.
func boxOwnUnread(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, errBoxOwnUnread) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return heldByAnotherProgram(err)
}

// heldByAnotherProgram reports an open or read Windows refused because
// another program holds the file: ERROR_SHARING_VIOLATION or
// ERROR_LOCK_VIOLATION.
func heldByAnotherProgram(err error) bool {
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 32 || errno == 33)
}

// renameRefused reports a rename Windows refused as access denied
// (ERROR_ACCESS_DENIED), as it refuses replacing a file another program
// holds open without sharing its deletion.
func renameRefused(err error) bool {
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && errno == 5
}

// configureBoxOwnApps sets box-own to exactly apps, leaving out a name
// outside the box grammar with one log line. The proof set changes before
// the policy, so an app that leaves is refused even when the policy change
// fails.
func (r *runtimeRights) configureBoxOwnApps(apps []string) error {
	live := map[string]bool{}
	configured := make([]rightspolicy.BoxOwn, 0, len(apps))
	for _, app := range apps {
		if !identity.ValidBoxApp(app) {
			log.Printf("rights: the kept declaration %q is no box application name, so its boxes do not keep their own chats", app)
			continue
		}
		live[app] = true
		configured = append(configured, rightspolicy.BoxOwn{App: app, Proved: r.boxOwnProof(app)})
	}
	r.boxOwn.live.Store(&live)
	r.setup.Lock()
	defer r.setup.Unlock()
	return r.policy.ReplaceBoxOwn(configured, rightsRevisionLabel)
}

func (r *runtimeRights) boxOwnProof(app string) func(context.Context, rights.Subject) bool {
	proven := boxOwnProven(app)
	return func(ctx context.Context, subject rights.Subject) bool {
		return r.boxOwn.has(app) && proven(ctx, subject)
	}
}

// boxOwnReading is one kept registration's box-own reading without its
// proof: readable is false when its Panel manifest could not be parsed,
// declares whether it is enabled with both a box and an agent section, and
// revision names the registration it was read at.
type boxOwnReading struct {
	readable, declares bool
	revision           string
}

// boxOwnReadings reads every kept registration under one read lock. ok is
// false when the registrations could not be read at all.
func (d *applicationDirectory) boxOwnReadings(ctx context.Context) (map[string]boxOwnReading, bool) {
	if !d.lockRead(ctx) {
		return nil, false
	}
	defer d.mu.RUnlock()
	if d.v3 == nil {
		return nil, false
	}
	out := make(map[string]boxOwnReading, len(d.v3.entries))
	for name, entry := range d.v3.entries {
		f := d.v3.files[name]
		if entry.State != "enabled" || !entry.servesApplication(name) || f.Panel == nil {
			out[name] = boxOwnReading{readable: true}
			continue
		}
		v, err := parseKeptPanel(f.Panel, name, f.Raw)
		if err != nil {
			out[name] = boxOwnReading{}
			continue
		}
		out[name] = boxOwnReading{readable: true, declares: v.Box != nil && panelHasAgentSection(v), revision: entry.Revision + "/" + entry.FileRevision}
	}
	return out, true
}

// boxOwnSignatureLocked names every registration's state and revision, so
// an unlock sees whether a commit changed them.
func (d *applicationDirectory) boxOwnSignatureLocked() string {
	if d.v3 == nil {
		return ""
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(d.v3.entries)) {
		e := d.v3.entries[name]
		b.WriteString(name + "\x00" + e.State + "\x00" + e.Revision + "\x00" + e.FileRevision + "\x00")
	}
	return b.String()
}

// boxOwnCommittedLocked reports, under the write lock, whether the
// registrations changed since the last refresh began, with the holder's
// context for the refresh. A holder without a context leaves the refresh
// to the next unlock that has one.
func (d *applicationDirectory) boxOwnCommittedLocked() (context.Context, bool) {
	if d.boxOwnRefresh.Load() == nil {
		return nil, false
	}
	signature := d.boxOwnSignatureLocked()
	if signature == d.boxOwnSeen || d.lockCtx == nil {
		return nil, false
	}
	d.boxOwnSeen = signature
	return d.lockCtx, true
}

// boxOwnProve proves name's kept declaration under the runtime's trust
// rule. errBoxOwnUnread and the errors boxOwnUnread accepts mean it could
// not be read; any other error is a refusal.
func (d *applicationDirectory) boxOwnProve(ctx context.Context, name string) error {
	if d.panelProof != nil {
		return d.panelProof(ctx, name)
	}
	if !d.lockRead(ctx) {
		return errBoxOwnUnread
	}
	snapshot := d.panelAdopterSnapshotLocked(ctx, name)
	d.mu.RUnlock()
	return d.provePanelAdopter(ctx, name, snapshot)
}

// refreshBoxOwn runs the runtime's box-own refresh, if one is configured,
// for a commit when app is empty or for app's refused box, and reports
// whether the set changed.
func (d *applicationDirectory) refreshBoxOwn(ctx context.Context, app string) bool {
	refresh := d.boxOwnRefresh.Load()
	return refresh != nil && (*refresh)(ctx, app)
}
