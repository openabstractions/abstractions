package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// connectionsFile holds the person's acts that self-registered.json cannot
// carry for an earlier runtime: turn_on and install enrollments, and Not now
// answers. A runtime before the bases existed never reads it, and
// self-registered.json keeps only what that runtime accepts: pending entries
// and question marks.
const (
	connectionsFile  = "connections.json"
	connectionsLimit = 1 << 20
	// unreadableStamp names the time in a moved-aside file's name.
	unreadableStamp = "20060102T150405.000000000Z"
)

// connectionRecord is one app's record in connections.json. Mark is an
// agent mark that rests on Turn on or an install; AtMs is the time of the
// person's act it records, which orders it against removals and question
// answers. NotNow is the person's Not now.
type connectionRecord struct {
	Mark   *selfMark    `json:"mark,omitempty"`
	AtMs   int64        `json:"at_ms,omitempty"`
	NotNow *notNowEntry `json:"not_now,omitempty"`
}

// actMs is the time of the act r's mark records.
func (r connectionRecord) actMs() int64 {
	if r.AtMs > 0 {
		return r.AtMs
	}
	if r.Mark != nil && r.Mark.Agent != nil {
		return r.Mark.Agent.AnsweredMs
	}
	return 0
}

// connectionMark reports whether m belongs in connections.json: an agent
// mark that rests on Turn on or an install, or carries their evidence. A
// runtime before the bases refuses every such field in self-registered.json.
func connectionMark(m selfMark) bool {
	a := m.Agent
	if m.Kind != "agent" || a == nil {
		return false
	}
	if a.Basis != "" || a.TurnedOnBy != "" || a.TurnedOnRevision != "" || a.Install != "" {
		return true
	}
	if a.KeptRelease != nil && a.KeptRelease.Question == "" {
		return true
	}
	updates := append([]*applicationAgentUpdate{a.Update}, a.UpdateHistory...)
	for _, u := range updates {
		if u == nil {
			continue
		}
		for _, member := range u.Members {
			if c := member.Maintenance; c != nil && (c.Basis != "" || c.TurnedOnBy != "" || c.Install != "") {
				return true
			}
		}
	}
	return false
}

// splitSelfMarks parts marks into those self-registered.json keeps and the
// connection marks.
func splitSelfMarks(marks map[string]selfMark) (self, connections map[string]selfMark) {
	self, connections = map[string]selfMark{}, map[string]selfMark{}
	for name, m := range marks {
		if connectionMark(m) {
			connections[name] = m
		} else {
			self[name] = m
		}
	}
	return self, connections
}

// enrolledActMs is the answer time of an enrolled mark, and zero for any
// other mark.
func enrolledActMs(m selfMark) int64 {
	if m.Kind != "agent" || m.Agent == nil || m.Agent.State != "enrolled" {
		return 0
	}
	return m.Agent.AnsweredMs
}

// moveAsideUnreadable keeps an unreadable state file as
// <name>.unreadable-<time> so the start goes on without it.
func moveAsideUnreadable(path string, cause error) {
	aside := fmt.Sprintf("%s.unreadable-%s", path, time.Now().UTC().Format(unreadableStamp))
	if err := os.Rename(path, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("applications: an unreadable state file could not be moved aside; it is read as empty", "file", path, "cause", cause, "error", err)
		return
	}
	slog.Warn("applications: an unreadable state file was moved aside and the start goes on", "file", path, "kept", aside, "cause", cause)
}

// decodeSelfFile reads self-registered.json bytes entry by entry. An entry
// that breaks the mark rules reads as no mark for that app, with a log
// line, and its bytes are kept in kept until the person acts on that app.
// ok is false when the file as a whole cannot be read.
func (d *applicationDirectory) decodeSelfFile(raw []byte) (marks map[string]selfMark, kept map[string]json.RawMessage, ok bool) {
	marks, kept = map[string]selfMark{}, map[string]json.RawMessage{}
	if raw == nil {
		return marks, kept, true
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &all); err != nil || all == nil || len(all) > 64 {
		return marks, kept, false
	}
	for name, entry := range all {
		one, err := json.Marshal(map[string]json.RawMessage{name: entry})
		got := map[string]selfMark{}
		if err == nil {
			err = decodeApplicationSelfMarks(one, &got)
		}
		m, found := got[name]
		if err == nil && (!found || m.Kind == "agent" && m.Agent.Account != d.owner) {
			err = errors.New("the mark belongs to another account")
		}
		if err != nil {
			slog.Warn("applications: a self-registered entry cannot be read; the app reads not connected", "app", name, "error", err)
			kept[name] = append(json.RawMessage(nil), entry...)
			continue
		}
		marks[name] = m
	}
	return marks, kept, true
}

// encodeSelfFile writes marks with the kept entries of apps marks does not
// name. With nothing kept the bytes are those of marks alone.
func encodeSelfFile(marks map[string]selfMark, kept map[string]json.RawMessage) ([]byte, error) {
	out := map[string]json.RawMessage{}
	for name, entry := range kept {
		if _, named := marks[name]; !named {
			out[name] = entry
		}
	}
	if len(out) == 0 {
		return json.Marshal(marks)
	}
	for name, m := range marks {
		b, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		out[name] = b
	}
	return json.Marshal(out)
}

// decodeConnections reads connections.json bytes. An entry that cannot be
// read, or whose mark is not a known connection mark of this account, reads
// as not connected for that app, with a log line, and its bytes are kept in
// kept until the person acts on that app. ok is false when the file as a
// whole cannot be read.
func decodeConnections(raw []byte, owner string) (records map[string]connectionRecord, kept map[string]json.RawMessage, ok bool) {
	records, kept = map[string]connectionRecord{}, map[string]json.RawMessage{}
	if raw == nil {
		return records, kept, true
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &all); err != nil || all == nil {
		return records, kept, false
	}
	for name, entry := range all {
		var r connectionRecord
		dec := json.NewDecoder(bytes.NewReader(entry))
		dec.DisallowUnknownFields()
		err := dec.Decode(&r)
		// A mark names an app; a Not now may name a program registration.
		if err == nil && (name == "" || len(name) > 4096 || !utf8.ValidString(name) || r.Mark != nil && !providerName.MatchString(name)) {
			err = errors.New("the app name is invalid")
		}
		if err == nil && r.Mark != nil {
			normalizeAgentCompanions(r.Mark.Agent)
			if !connectionMark(*r.Mark) || !r.Mark.valid() || r.Mark.Agent.Account != owner {
				err = errors.New("the mark is no known connection of this account")
			}
		}
		if err != nil {
			slog.Warn("applications: a connection record cannot be read; the app reads not connected", "app", name, "error", err)
			kept[name] = append(json.RawMessage(nil), entry...)
			continue
		}
		records[name] = r
	}
	return records, kept, true
}

// readConnections reads connections.json. A file that cannot be read as a
// whole is moved aside, and every app in it reads not connected.
func (d *applicationDirectory) readConnections(ctx context.Context) map[string]connectionRecord {
	records, _ := d.readConnectionsKept(ctx)
	return records
}

// readConnectionsKept is readConnections with the names of the entries that
// cannot be read.
func (d *applicationDirectory) readConnectionsKept(ctx context.Context) (map[string]connectionRecord, map[string]json.RawMessage) {
	path := filepath.Join(d.dir, connectionsFile)
	raw, err := cas.ReadLimitContext(ctx, path, connectionsLimit)
	if errors.Is(err, cas.ErrTooLarge) {
		moveAsideUnreadable(path, err)
		return map[string]connectionRecord{}, nil
	}
	if err != nil {
		slog.Warn("applications: connection records unreadable; every app in them reads not connected", "error", err)
		return map[string]connectionRecord{}, nil
	}
	records, kept, ok := decodeConnections(raw, d.owner)
	if !ok {
		moveAsideUnreadable(path, errors.New("not a connection record file"))
	}
	return records, kept
}

// editConnections writes connections.json; only setConnectionMark and
// clearConnectionMarks call it. Entries it cannot read stay as they are
// unless edit names their app.
func (d *applicationDirectory) editConnections(ctx context.Context, edit func(records map[string]connectionRecord, kept map[string]json.RawMessage) (touched []string)) error {
	path := filepath.Join(d.dir, connectionsFile)
	return cas.ChangeLimitContext(ctx, path, connectionsLimit, func(current []byte) ([]byte, error) {
		records, kept, ok := decodeConnections(current, d.owner)
		if !ok {
			// The whole file is unreadable: keep it beside, and write anew.
			aside := fmt.Sprintf("%s.unreadable-%s", path, time.Now().UTC().Format(unreadableStamp))
			if err := cas.ReplaceLimit(aside, connectionsLimit, current); err != nil {
				return nil, err
			}
			slog.Warn("applications: unreadable connection records were kept aside and written anew", "kept", aside)
		}
		before := maps.Clone(records)
		keptBefore := len(kept)
		for _, name := range edit(records, kept) {
			delete(kept, name)
		}
		if ok && current != nil && len(kept) == keptBefore && maps.EqualFunc(before, records, connectionRecordEqual) {
			return current, nil
		}
		out := map[string]json.RawMessage{}
		for name, entry := range kept {
			out[name] = entry
		}
		for name, r := range records {
			if r.Mark == nil && r.NotNow == nil {
				continue
			}
			b, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			out[name] = b
		}
		return json.Marshal(out)
	})
}

func connectionRecordEqual(a, b connectionRecord) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return bytes.Equal(ra, rb)
}

// setConnectionMark records app name's turn_on or install mark, or its Not
// now, whichever is set, in connections.json alone. A mark of a new act is
// stamped with the later of now and one millisecond after the app's newest
// removal, and after the time the removal records were set aside, so a
// clock that stepped back never orders it before them. A mark of the act
// already recorded keeps its time.
func (d *applicationDirectory) setConnectionMark(ctx context.Context, name string, mark *selfMark, notNow *notNowEntry) error {
	if mark != nil && !connectionMark(*mark) {
		return errors.New("applications: only a turn_on or install enrollment is a connection mark")
	}
	facts := d.readRemovalFacts(ctx)
	return d.editConnections(ctx, func(records map[string]connectionRecord, kept map[string]json.RawMessage) []string {
		r := records[name]
		if mark != nil {
			copied := *mark
			sameAct := r.Mark != nil && r.Mark.Agent != nil && copied.Agent != nil && r.Mark.Agent.Basis == copied.Agent.Basis && r.Mark.Agent.AnsweredMs == copied.Agent.AnsweredMs && r.AtMs > 0
			if !sameAct {
				at := d.now().UnixMilli()
				if removed, ok := facts.at[name]; ok && removed.UnixMilli()+1 > at {
					at = removed.UnixMilli() + 1
				}
				if !facts.setAside.IsZero() && facts.setAside.UnixMilli()+1 > at {
					at = facts.setAside.UnixMilli() + 1
				}
				r.AtMs = at
			}
			r.Mark = &copied
		}
		if notNow != nil {
			copied := *notNow
			r.NotNow = &copied
		}
		records[name] = r
		return []string{name}
	})
}

// clearConnectionMarks clears what clear names in connections.json. With
// removal set it is the person's Turn off: the removal record is written
// first, stamped with the later of now and one millisecond after the app's
// newest mark, and self-registered.json is written after it by the caller,
// so a crash between the writes leaves the removal as the newest act.
func (d *applicationDirectory) clearConnectionMarks(ctx context.Context, removal *applicationRemoval, clear func(name string, r *connectionRecord) bool) error {
	if removal != nil {
		if d.v3 == nil {
			return errors.New("applications: removal records unavailable")
		}
		if newest := d.newestMarkMs(ctx, removal.Application); newest+1 > removal.RemovedAt.UnixMilli() {
			removal.RemovedAt = time.UnixMilli(newest + 1).UTC()
		}
		if err := d.v3.recordRemoval(ctx, *removal); err != nil {
			return err
		}
	}
	return d.editConnections(ctx, func(records map[string]connectionRecord, kept map[string]json.RawMessage) []string {
		var touched []string
		for name, r := range records {
			if clear(name, &r) {
				records[name] = r
				touched = append(touched, name)
			}
		}
		// An entry that cannot be read is offered as an empty record; clearing
		// it is the person acting on that app.
		for name := range kept {
			if _, readable := records[name]; readable {
				continue
			}
			var r connectionRecord
			if clear(name, &r) {
				touched = append(touched, name)
			}
		}
		return touched
	})
}

// newestMarkMs is the time of name's newest recorded act: its connection
// record, readable or withheld, and its self-registered mark.
func (d *applicationDirectory) newestMarkMs(ctx context.Context, name string) int64 {
	var newest int64
	if r, ok := d.readConnections(ctx)[name]; ok {
		newest = r.actMs()
		if r.NotNow != nil && r.NotNow.At.UnixMilli() > newest {
			newest = r.NotNow.At.UnixMilli()
		}
	}
	if raw, err := cas.ReadLimitContext(ctx, filepath.Join(d.dir, selfRegisteredFile), 600<<10); err == nil {
		marks, _, _ := d.decodeSelfFile(raw)
		if at := enrolledActMs(marks[name]); at > newest {
			newest = at
		}
	}
	return newest
}

// setConnectionMarksOf writes each new or changed connection mark of next
// through setConnectionMark.
func (d *applicationDirectory) setConnectionMarksOf(ctx context.Context, next map[string]selfMark) error {
	_, want := splitSelfMarks(next)
	records := d.readConnections(ctx)
	for name, m := range want {
		if r, ok := records[name]; ok && r.Mark != nil && connectionRecordEqual(connectionRecord{Mark: r.Mark}, connectionRecord{Mark: &m}) {
			continue
		}
		if err := d.setConnectionMark(ctx, name, &m, nil); err != nil {
			return err
		}
	}
	return nil
}

// clearConnectionMarksOf clears through clearConnectionMarks each mark of
// connections.json that next drops. A withheld record, one the view does
// not show, stays until next names its app.
func (d *applicationDirectory) clearConnectionMarksOf(ctx context.Context, next map[string]selfMark, withheld map[string]bool) error {
	_, want := splitSelfMarks(next)
	records := d.readConnections(ctx)
	drop := func(name string, r connectionRecord) bool {
		_, wanted := want[name]
		return r.Mark != nil && !wanted && !withheld[name]
	}
	gone := false
	for name, r := range records {
		gone = gone || drop(name, r)
	}
	if !gone {
		return nil
	}
	return d.clearConnectionMarks(ctx, nil, func(name string, r *connectionRecord) bool {
		if !drop(name, *r) {
			return false
		}
		r.Mark, r.AtMs = nil, 0
		return true
	})
}

// removalFacts is what the removal records say about the order of the
// person's acts: each app's newest removal, whether the records could be
// read, and the newest time they were set aside as damaged.
type removalFacts struct {
	at       map[string]time.Time
	readable bool
	setAside time.Time
}

func (d *applicationDirectory) removalsFolder() string {
	return filepath.Dir(nativeRegistrationPath(filepath.Dir(d.dir)))
}

// readRemovalFacts reads the removal records beside the registrations.
func (d *applicationDirectory) readRemovalFacts(ctx context.Context) removalFacts {
	folder := d.removalsFolder()
	facts := removalFacts{at: map[string]time.Time{}, setAside: removalsSetAsideAt(folder)}
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(folder, applicationRemovalsFile), applicationRemovalsLimit)
	var all applicationRemovals
	if err == nil {
		all, err = decodeApplicationRemovals(raw)
	}
	if err != nil {
		slog.Warn("applications: removal records unreadable; no turn_on or install connection admits until they are", "error", err)
		return facts
	}
	facts.readable = true
	for _, r := range all.Removals {
		if r.RemovedAt.After(facts.at[r.Application]) {
			facts.at[r.Application] = r.RemovedAt
		}
	}
	return facts
}

// removalsSetAsideAt is the newest time a damaged removal file was set
// aside in folder, read from the kept copies' names.
func removalsSetAsideAt(folder string) time.Time {
	var newest time.Time
	entries, err := os.ReadDir(folder)
	if err != nil {
		return newest
	}
	prefix := applicationRemovalsFile + "."
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, applicationRemovalsDamagedSuffix) {
			continue
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(name, prefix), applicationRemovalsDamagedSuffix)
		if at, err := time.Parse(unreadableStamp, stamp); err == nil && at.After(newest) {
			newest = at
		}
	}
	return newest
}

// mergeConnectionMarks adds the connection records' marks to the marks of
// self-registered.json. Per app the person's newest act wins: a connection
// record's time, a question mark's answer time, and the newest removal's
// time. On equal times the removal wins. stale names the marks a newer
// removal overrides; withheld names the connection records that admit
// nothing and stay on disk: all of them while the removal records cannot
// be read, and those older than the time the removal records were set
// aside.
func mergeConnectionMarks(self map[string]selfMark, records map[string]connectionRecord, facts removalFacts) (merged map[string]selfMark, stale []string, withheld map[string]bool) {
	merged, withheld = maps.Clone(self), map[string]bool{}
	fromRecord := map[string]bool{}
	for name, r := range records {
		if r.Mark == nil {
			continue
		}
		at := r.actMs()
		if !facts.readable || !facts.setAside.IsZero() && at <= facts.setAside.UnixMilli() {
			withheld[name] = true
			continue
		}
		if removed, ok := facts.at[name]; ok && removed.UnixMilli() >= at {
			stale = append(stale, name)
			if enrolledActMs(self[name]) <= removed.UnixMilli() && enrolledActMs(self[name]) > 0 {
				delete(merged, name)
			}
			continue
		}
		if enrolledActMs(self[name]) > at {
			continue
		}
		merged[name] = *r.Mark
		fromRecord[name] = true
	}
	if !facts.readable {
		return merged, stale, withheld
	}
	for name, m := range self {
		at := enrolledActMs(m)
		if at == 0 || fromRecord[name] {
			continue
		}
		if removed, ok := facts.at[name]; ok && removed.UnixMilli() >= at {
			delete(merged, name)
			if !containsName(stale, name) {
				stale = append(stale, name)
			}
		}
	}
	return merged, stale, withheld
}

func containsName(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// markView is what the marks read as: self-registered.json's marks with
// the connection records merged in, the file's bytes, its entries that
// cannot be read, and the records that stay withheld.
type markView struct {
	marks    map[string]selfMark
	selfRaw  []byte
	selfKept map[string]json.RawMessage
	stale    []string
	withheld map[string]bool
	// moved reports that self-registered.json still holds connection marks
	// an earlier build wrote there, or entries that cannot be read.
	moved bool
	// removalsReadable reports whether the removal records could be read.
	removalsReadable bool
}

// viewMarks merges selfRaw, the bytes of self-registered.json, with the
// connection records and the removal records. Connection marks found in
// self-registered.json count as records of their own answer time.
func (d *applicationDirectory) viewMarks(ctx context.Context, selfRaw []byte) markView {
	self, kept, _ := d.decodeSelfFile(selfRaw)
	keptInSelf := len(kept) > 0
	for name, entry := range d.readSelfKept(ctx) {
		if _, readable := self[name]; !readable {
			if _, own := kept[name]; !own {
				kept[name] = entry
			}
		}
	}
	records := d.readConnections(ctx)
	self, inSelf := splitSelfMarks(self)
	for name, m := range inSelf {
		if r, ok := records[name]; ok && r.Mark != nil && r.actMs() >= enrolledActMs(m) {
			continue
		}
		copied := m
		records[name] = connectionRecord{Mark: &copied, AtMs: m.Agent.AnsweredMs, NotNow: records[name].NotNow}
	}
	facts := d.readRemovalFacts(ctx)
	merged, stale, withheld := mergeConnectionMarks(self, records, facts)
	// An entry of self-registered.json that cannot be read may be a Remove,
	// the person's no. Its app's turn_on or install mark admits nothing and
	// stays on disk, as while the removal records cannot be read.
	for name := range kept {
		if r, ok := records[name]; ok && r.Mark != nil {
			if _, shown := merged[name]; shown && connectionMark(merged[name]) {
				delete(merged, name)
			}
			withheld[name] = true
			stale = slices.DeleteFunc(stale, func(s string) bool { return s == name })
		}
	}
	return markView{marks: merged, selfRaw: selfRaw, selfKept: kept, stale: stale, withheld: withheld, moved: len(inSelf) > 0 || keptInSelf, removalsReadable: facts.readable}
}

// writeMarksLocked writes next: its connection marks to connections.json
// through setConnectionMark and clearConnectionMarks, then the rest to
// self-registered.json, whose bytes must still be base. check sees the
// current marks of both files before the write.
func (d *applicationDirectory) writeMarksLocked(ctx context.Context, base []byte, next map[string]selfMark, check func(current map[string]selfMark) error) ([]byte, error) {
	path := filepath.Join(d.dir, selfRegisteredFile)
	current, err := cas.ReadLimitContext(ctx, path, d.store.MaxBytes)
	if err != nil {
		return nil, err
	}
	if (current == nil) != (base == nil) || !bytes.Equal(current, base) {
		return nil, cas.ErrMoved
	}
	view := d.viewMarks(ctx, current)
	if check != nil {
		all := maps.Clone(view.marks)
		for name, r := range d.readConnections(ctx) {
			if _, shown := all[name]; !shown && r.Mark != nil {
				all[name] = *r.Mark
			}
		}
		if err := check(all); err != nil {
			return nil, err
		}
	}
	// Clears come before self-registered.json and sets after it, so a write
	// that fails or stops between leaves the app less connected.
	if err := d.clearConnectionMarksOf(ctx, next, view.withheld); err != nil {
		return nil, err
	}
	// A mark that moves out of self-registered.json, unchanged, is written
	// to connections.json first, so a write that stops between leaves it in
	// both files and the reader takes either.
	if err := d.setConnectionMarksOf(ctx, movingMarks(d, current, next)); err != nil {
		return nil, err
	}
	// Entries that cannot be read move beside the file before it is
	// written without them; 0.9.0 refuses a file it cannot read.
	if err := d.keepSelfEntries(ctx, view.selfKept, next); err != nil {
		return nil, err
	}
	selfPart, _ := splitSelfMarks(next)
	raw, err := encodeSelfFile(selfPart, nil)
	if err != nil {
		return nil, err
	}
	err = cas.ChangeLimitContext(ctx, path, d.store.MaxBytes, func(now []byte) ([]byte, error) {
		if (now == nil) != (base == nil) || !bytes.Equal(now, base) {
			return nil, cas.ErrMoved
		}
		return raw, nil
	})
	if err != nil {
		return nil, err
	}
	if err := d.setConnectionMarksOf(ctx, next); err != nil {
		return nil, err
	}
	return raw, nil
}

// movingMarks is the part of next's connection marks that self-registered.json
// already holds with the same value.
func movingMarks(d *applicationDirectory, selfRaw []byte, next map[string]selfMark) map[string]selfMark {
	self, _, _ := d.decodeSelfFile(selfRaw)
	_, inSelf := splitSelfMarks(self)
	_, want := splitSelfMarks(next)
	out := map[string]selfMark{}
	for name, m := range want {
		old, ok := inSelf[name]
		if ok && connectionRecordEqual(connectionRecord{Mark: &old}, connectionRecord{Mark: &m}) {
			out[name] = m
		}
	}
	return out
}

// fenceConnections adds connections.json, as it reads now, to the files a
// message publication must still find unchanged.
func (d *applicationDirectory) fenceConnections(ctx context.Context, facts *messagePublicationFacts) error {
	path := filepath.Join(d.dir, connectionsFile)
	raw, err := cas.ReadLimitContext(ctx, path, connectionsLimit)
	if err != nil {
		return err
	}
	facts.raw = append(facts.raw, messagePartyInput{path: path, limit: connectionsLimit, raw: raw})
	return nil
}

// selfKeptFile holds the entries of self-registered.json that could not be
// read, beside the file an earlier runtime reads. An entry stays until the
// person acts on its app.
const selfKeptFile = "self-registered.kept.json"

// readSelfKept reads the kept entries. A file that cannot be read is moved
// aside, and its apps' entries are lost from the view only.
func (d *applicationDirectory) readSelfKept(ctx context.Context) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	path := filepath.Join(d.dir, selfKeptFile)
	raw, err := cas.ReadLimitContext(ctx, path, d.store.MaxBytes)
	if err != nil {
		slog.Warn("applications: kept self-registered entries unreadable", "error", err)
		return out
	}
	if raw != nil && (json.Unmarshal(raw, &out) != nil || out == nil) {
		moveAsideUnreadable(path, errors.New("not a kept entry file"))
		return map[string]json.RawMessage{}
	}
	return out
}

// keepSelfEntries writes kept, minus the apps next names, as the kept
// entries.
func (d *applicationDirectory) keepSelfEntries(ctx context.Context, kept map[string]json.RawMessage, next map[string]selfMark) error {
	path := filepath.Join(d.dir, selfKeptFile)
	if _, err := os.Stat(path); len(kept) == 0 && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return cas.ChangeLimitContext(ctx, path, d.store.MaxBytes, func(current []byte) ([]byte, error) {
		out := map[string]json.RawMessage{}
		for name, entry := range kept {
			if _, acted := next[name]; !acted {
				out[name] = entry
			}
		}
		raw, err := json.Marshal(out)
		if err != nil || bytes.Equal(raw, current) {
			return current, err
		}
		return raw, nil
	})
}
