package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/appstate"
)

// appConnection is what the runtime learned about one app's connection in
// this account: the last connectApp outcome, the last check of the app's
// settings and the start of the newest helper a chat attached.
type appConnection struct {
	InProgress   bool
	Failure      string
	Checked      bool
	Connected    bool
	CheckReason  string
	Unread       bool // the helper answered that it could not read the settings
	UpdatedAt    time.Time
	RunningAtUpd bool
	AttachedAt   time.Time
	Running      bool
	Chats        int
	AppMissing   bool
	By           applications.ConnectedBy
	HasBy        bool
	InstalledAt  time.Time
	Integration  string
	AppVersion   string
}

// appConnections holds every app's connection facts and wakes the readers
// of ObserveConnections when one changes.
type appConnections struct {
	mu      sync.Mutex
	records map[string]appConnection
	changed chan struct{}
	// owed is set while a reader holds rows drawn before the directory's
	// current holder took it; the next release of the directory wakes the
	// readers.
	owed bool
	// version counts the changes of the records and of the registrations
	// (update and wake).
	version uint64
	// file keeps the facts that outlive a runtime restart; empty keeps
	// them in memory.
	file string
}

// keptConnection is the part of a record that survives a restart: when the
// app's settings were last written, whether the app ran then, the helper's
// last attach, and what made the connection.
type keptConnection struct {
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
	RunningAtUpd bool      `json:"running_at_update,omitempty"`
	AttachedAt   time.Time `json:"attached_at,omitzero"`
	By           string    `json:"by,omitempty"`
	InstalledAt  time.Time `json:"installed_at,omitzero"`
}

// open reads the kept facts from file. An unreadable file starts empty and
// writes one log line.
func (c *appConnections) open(file string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.file = file
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	kept := map[string]keptConnection{}
	if err == nil {
		err = json.Unmarshal(raw, &kept)
	}
	if err != nil {
		log.Printf("applications: the kept connection facts in %s do not read; starting from none: %v", file, err)
		return
	}
	if c.records == nil {
		c.records = map[string]appConnection{}
	}
	for name, k := range kept {
		r := c.records[name]
		r.UpdatedAt, r.RunningAtUpd, r.AttachedAt, r.InstalledAt = k.UpdatedAt, k.RunningAtUpd, k.AttachedAt, k.InstalledAt
		if k.By != "" {
			r.By, r.HasBy = applications.ConnectedBy(k.By), true
		}
		c.records[name] = r
	}
}

// saveLocked writes the kept facts. A failed write keeps the facts in
// memory and writes one log line.
func (c *appConnections) saveLocked() {
	if c.file == "" {
		return
	}
	kept := map[string]keptConnection{}
	for name, r := range c.records {
		k := keptConnection{UpdatedAt: r.UpdatedAt, RunningAtUpd: r.RunningAtUpd, AttachedAt: r.AttachedAt, InstalledAt: r.InstalledAt}
		if r.HasBy {
			k.By = string(r.By)
		}
		if k != (keptConnection{}) {
			kept[name] = k
		}
	}
	raw, _ := json.Marshal(kept)
	if err := rawcas.ReplaceLimit(c.file, 1<<20, raw); err != nil {
		log.Printf("applications: the connection facts were not kept: %v", err)
	}
}

// attached records that a chat's helper, started at the given time, opened
// its inbox. The newest start counts: a helper that ran before the app's
// settings were written says nothing about them.
func (c *appConnections) attached(name string, started time.Time) {
	c.update(name, func(r *appConnection) {
		if started.After(r.AttachedAt) {
			r.AttachedAt = started
		}
	})
}

// update applies edit to the app's record and wakes the waiting readers.
func (c *appConnections) update(name string, edit func(*appConnection)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.records == nil {
		c.records = map[string]appConnection{}
	}
	r := c.records[name]
	before := r
	edit(&r)
	c.records[name] = r
	c.version++
	if before.UpdatedAt != r.UpdatedAt || before.AttachedAt != r.AttachedAt || before.By != r.By || before.InstalledAt != r.InstalledAt || before.RunningAtUpd != r.RunningAtUpd {
		c.saveLocked()
	}
	c.wakeLocked()
}

// wake tells the waiting readers that a row may have changed: a
// registration or removal changed outside these records.
func (c *appConnections) wake() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	c.wakeLocked()
}

func (c *appConnections) wakeLocked() {
	if c.changed != nil {
		close(c.changed)
	}
	c.changed = make(chan struct{})
}

// owe records that a reader was answered the rows drawn last while
// another caller held the directory.
func (c *appConnections) owe() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.owed = true
}

// settle wakes the waiting readers once after the directory's release when
// a reader holds rows drawn before it; with none owed it wakes nobody.
func (c *appConnections) settle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owed {
		c.owed = false
		c.wakeLocked()
	}
}

// read returns a copy of the records and the channel closed at the next
// change.
func (c *appConnections) read() (map[string]appConnection, <-chan struct{}) {
	records, changed, _ := c.readVersion()
	return records, changed
}

// readVersion is read with the version of the records and registrations
// it saw.
func (c *appConnections) readVersion() (map[string]appConnection, <-chan struct{}, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	out := make(map[string]appConnection, len(c.records))
	for k, v := range c.records {
		out[k] = v
	}
	return out, c.changed, c.version
}

// appConnectionsFile keeps each app's connection facts across restarts.
const appConnectionsFile = "app-connections.json"

// connectionState maps the decided state onto the wire's.
var connectionState = map[appstate.State]applications.ConnectionState{
	appstate.Connected:     applications.ConnectionStateConnected,
	appstate.NeedsRestart:  applications.ConnectionStateNeedsRestart,
	appstate.Connecting:    applications.ConnectionStateConnecting,
	appstate.CouldntCheck:  applications.ConnectionStateCouldntCheck,
	appstate.Failed:        applications.ConnectionStateFailed,
	appstate.TurnedOff:     applications.ConnectionStateTurnedOff,
	appstate.NotTurnedOn:   applications.ConnectionStateNotTurnedOn,
	appstate.AppMissing:    applications.ConnectionStateAppMissing,
	appstate.WaitingForYou: applications.ConnectionStateWaitingForYou,
}

// examined reports whether a check or a connection of the app's settings
// ran, or runs, in this runtime. A chat's attach and the facts kept from an
// earlier runtime say nothing about the settings now.
func (r appConnection) examined() bool {
	return r.InProgress || r.Failure != "" || r.Checked || r.CheckReason != "" || r.Unread || r.AppMissing
}

// connectionRow decides one registered app's row from its record. known is
// false for an app nothing examined: registered and kept is connected. on is
// false for an agent app that is not enrolled in this account: its row reads
// "Not turned on yet" whatever its record says.
func connectionRow(name, title, revision, publisher string, r appConnection, known, on, waits bool) applications.ApplicationConnection {
	facts := appstate.Facts{AppInstalled: !r.AppMissing, EverOn: on, InProgress: r.InProgress, ChangeWaits: waits, Failure: r.Failure,
		Checked: !known || r.Checked, Connected: !known || r.Connected, UpdatedAt: r.UpdatedAt, RunningAtUpd: r.RunningAtUpd,
		AttachedAt: r.AttachedAt, Running: r.Running, Chats: r.Chats}
	state := appstate.Decide(facts)
	row := applications.ApplicationConnection{Application: name, Title: title, State: connectionState[state], Revision: revision,
		Running: r.Running, Chats: int32(min(r.Chats, 65535)), Publisher: publisher, IntegrationVersion: r.Integration, AppVersion: r.AppVersion}
	switch state {
	case appstate.Failed:
		row.Reason = r.Failure
	case appstate.CouldntCheck:
		row.Reason = r.CheckReason
	case appstate.AppMissing:
		row.Revision = ""
	}
	if !r.UpdatedAt.IsZero() {
		row.ConnectedAt = r.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if !r.InstalledAt.IsZero() {
		row.InstalledAt = r.InstalledAt.UTC().Format(time.RFC3339)
	}
	if r.HasBy {
		row.ConnectedBy = &r.By
	}
	return row
}

// connectionsSnapshot is every app of this account: each registered app
// with its decided state, and each app the person turned off. While another
// caller holds the directory, it answers the snapshot it drew last when no
// record or registration changed since; otherwise, and with none drawn yet,
// it waits for the directory.
func (d *applicationDirectory) connectionsSnapshot(ctx context.Context) ([]applications.ApplicationConnection, <-chan struct{}, error) {
	records, changed, version := d.connections.readVersion()
	if rows, ok := d.connectionsShown.readAt(version); ok {
		// The publisher refresh reads the directory too, so a held directory
		// answers before it.
		if !d.mu.TryRLock() {
			d.oweConnectionsRedraw()
			return rows, changed, nil
		}
		d.mu.RUnlock()
	}
	d.refreshMarkedPublishers(ctx, nil)
	if !d.mu.TryLock() {
		if rows, ok := d.connectionsShown.readAt(version); ok {
			d.oweConnectionsRedraw()
			return rows, changed, nil
		}
		if !d.lock(ctx) {
			return nil, nil, errors.New("registration")
		}
	} else {
		d.lockCtx = ctx
	}
	defer d.unlock()
	rows, err := d.connectionsSnapshotLocked(ctx, records)
	if err != nil {
		return nil, nil, err
	}
	d.connectionsShown.keep(rows, version)
	return rows, changed, nil
}

// oweConnectionsRedraw makes the release of the directory wake the readers
// answered the rows drawn last. A writer's release wakes them
// (releaseDirectoryLock). Held by readers alone, the directory is taken
// and released once by one waiting writer after those readers leave.
func (d *applicationDirectory) oweConnectionsRedraw() {
	d.connections.owe()
	if !d.mu.TryRLock() {
		// A writer holds the directory or waits for it: its release
		// follows the debt.
		return
	}
	d.mu.RUnlock()
	if !d.connectionsShown.flushing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		d.mu.Lock()
		d.connectionsShown.flushing.Store(false)
		d.releaseDirectoryLock()
	}()
}

// shownConnections is the snapshot the Apps page was last answered, with
// the version of the records and registrations it was drawn from.
type shownConnections struct {
	mu      sync.Mutex
	rows    []applications.ApplicationConnection
	version uint64
	ok      bool
	// flushing is set while one writer waits to take and release a
	// directory held by readers (oweConnectionsRedraw).
	flushing atomic.Bool
}

// readAt is the snapshot when it was drawn at version.
func (s *shownConnections) readAt(version uint64) ([]applications.ApplicationConnection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows), s.ok && s.version == version
}

func (s *shownConnections) keep(rows []applications.ApplicationConnection, version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows, s.version, s.ok = slices.Clone(rows), version, true
}

// connectionsSnapshotLocked draws the snapshot; the caller holds d.mu.
func (d *applicationDirectory) connectionsSnapshotLocked(ctx context.Context, records map[string]appConnection) ([]applications.ApplicationConnection, error) {
	if d.v3 == nil {
		return nil, errors.New("registration")
	}
	rows := []applications.ApplicationConnection{}
	// Enrollments that do not read leave every row as its record says.
	enrolled, enrolledErr := d.readRegistrationEnrollments(ctx)
	for name, entry := range d.v3.entries {
		_, on := enrolled[name]
		on = on || enrolledErr != nil || !d.declaresAgentSectionLocked(name)
		facts := d.v3.removalFor(name, entry.Revision, time.Time{})
		r := records[name]
		known := r.examined()
		if !known && on && enrolledErr == nil && applicationOffersCommand(d.v3.files[name].Raw, integrationConnectionUpdate) {
			// An integration with settings of its own reads connecting until
			// its first check answers. Enrollments that do not read leave
			// it without that default.
			r.InProgress, known = true, true
		}
		waits := d.changeWaits(ctx, d.v3.files[name].Source.Program)
		r.Running, r.Chats = d.runningNowLocked(name, r.Running)
		rows = append(rows, connectionRow(name, d.removalTitleLocked(facts.Application, facts.Title, facts.Program), entry.Revision, facts.Publisher, r, known, on, waits))
	}
	removals, err := d.v3.readRemovals(ctx)
	if err != nil {
		log.Printf("applications: removal records unreadable for the Apps page: %v", err)
	}
	for _, removed := range removals.Removals {
		if _, registered := d.v3.entries[removed.Application]; registered {
			continue
		}
		rows = append(rows, applications.ApplicationConnection{Application: removed.Application, Title: d.removalTitleLocked(removed.Application, removed.Title, removed.Program),
			State: applications.ConnectionStateTurnedOff, Revision: removed.Revision, Publisher: removed.Publisher})
	}
	rows = append(rows, d.heldConnectionRows()...)
	d.nameAgentHostsLocked(ctx, rows)
	slices.SortFunc(rows, func(a, b applications.ApplicationConnection) int {
		return strings.Compare(a.Application, b.Application)
	})
	return rows, nil
}

// connectionsCursor names one snapshot by its content.
func connectionsCursor(rows []applications.ApplicationConnection) string {
	raw, _ := json.Marshal(rows)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// connectionsPageSize is the most apps one ObserveConnections page carries.
const connectionsPageSize = 64

// connectionsNextMark joins a snapshot's cursor and the last app name a
// page sent into that page's next cursor.
const connectionsNextMark = ":"

// connectionsPage is the page of the snapshot rows, named by cursor, that
// follows the app named after; an empty after gives the first page.
func connectionsPage(cursor string, rows []applications.ApplicationConnection, after string) applications.ApplicationConnectionPage {
	start := 0
	if after != "" {
		start, _ = slices.BinarySearchFunc(rows, after, func(r applications.ApplicationConnection, name string) int {
			return strings.Compare(r.Application, name)
		})
		if start < len(rows) && rows[start].Application == after {
			start++
		}
	}
	end := min(len(rows), start+connectionsPageSize)
	page := applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: cursor, Applications: rows[start:end]}
	if end < len(rows) {
		page.Next = cursor + connectionsNextMark + rows[end-1].Application
	}
	return page
}

// observeConnections answers ObserveConnections after the caller's Program
// proof; authorize proves the bound Panel and runs again after each wait.
func (d *applicationDirectory) observeConnections(ctx context.Context, who rwire.Subject, cursor string, waitMs int64, authorize func() error) applications.ApplicationConnectionPage {
	refuse := func(outcome applications.Outcome, reason string) applications.ApplicationConnectionPage {
		return applications.ApplicationConnectionPage{Outcome: outcome, Applications: []applications.ApplicationConnection{}, Reason: reason}
	}
	if who.Account != d.owner || authorize == nil || authorize() != nil {
		return refuse(applications.OutcomeForbidden, "caller")
	}
	if cursor == "" && d.connectionsOpened != nil {
		d.connectionsOpened(ctx)
	}
	wait, cancel := context.WithTimeout(ctx, time.Duration(waitMs)*time.Millisecond)
	defer cancel()
	for {
		rows, changed, err := d.connectionsSnapshot(ctx)
		if err != nil {
			return refuse(applications.OutcomeUnavailable, err.Error())
		}
		now := connectionsCursor(rows)
		if snapshot, after, isNext := strings.Cut(cursor, connectionsNextMark); isNext {
			if snapshot != now {
				after = ""
			}
			return connectionsPage(now, rows, after)
		}
		if cursor == "" || cursor != now || waitMs == 0 {
			return connectionsPage(now, rows, "")
		}
		select {
		case <-changed:
		case <-wait.Done():
			return connectionsPage(now, rows, "")
		}
		if authorize() != nil {
			return refuse(applications.OutcomeForbidden, "caller")
		}
	}
}

// runningNowLocked is whether name's own program runs now, and in how many
// chats. An agent app runs while a chat of it holds an open inbox; its
// helper running without a chat leaves the app not running. Any other app
// keeps what its helper answered at the last check, reported. The caller
// holds d.mu.
func (d *applicationDirectory) runningNowLocked(name string, reported bool) (bool, int) {
	chats := 0
	if d.nativeInboxes != nil {
		chats = d.nativeInboxes.openChats(name)
	}
	if d.declaresAgentSectionLocked(name) {
		return chats > 0, chats
	}
	return reported || chats > 0, chats
}
