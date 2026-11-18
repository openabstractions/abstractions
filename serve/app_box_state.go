package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	localcas "github.com/openabstractions/abstraction-cas/go"
	cas "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// An app's box state decides whether OA starts it in its box (ruling
// decisions/RULING-2026-11-23-box-by-declaration.md). Two sources set it:
//
//   - the app's kept, OA-signed Panel manifest declaring a box
//     (ruling 2026-11-28 adopters-declared-only 2.4);
//   - the person's own choice, from the Panel's app page or from
//     `openabstractions box app`, which wins over the declaration.
//
// An app with neither runs outside a box. No setting covers every app.

// appBoxFile keeps the person's choices in the applications directory,
// beside descriptors.json: {"apps":{"<app>":true}}, true for boxed. Only the
// runtime writes it, for the person's operator door (SetBox).
const appBoxFile = "box.json"

// appBoxFileLimit bounds the file: maxAppBoxChoices names of at most 40 bytes.
const appBoxFileLimit = 64 << 10

// maxAppBoxChoices bounds the person's recorded choices.
const maxAppBoxChoices = 1024

// appBoxChoices is box.json.
type appBoxChoices struct {
	Apps map[string]bool `json:"apps"`
}

func decodeAppBoxChoices(data []byte) (map[string]bool, error) {
	var record appBoxChoices
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("box state: %w", err)
	}
	if record.Apps == nil || len(record.Apps) > maxAppBoxChoices {
		return nil, errors.New("box state: invalid record")
	}
	for app := range record.Apps {
		if !identity.ValidBoxApp(app) {
			return nil, fmt.Errorf("box state: invalid app name %q", app)
		}
	}
	return record.Apps, nil
}

// appBoxIn is app's state given the person's recorded choices and whether
// the app declares a box.
func appBoxIn(choices map[string]bool, app string, declared bool) (bool, wire.BoxSource) {
	if boxed, chosen := choices[app]; chosen {
		return boxed, wire.BoxSourcePerson
	}
	if declared {
		return true, wire.BoxSourceDeclaration
	}
	return false, wire.BoxSourceNone
}

// declaresBox reports whether app declares a box: its kept Panel manifest's
// box member with the runtime's proof, as ReadPanel answers it. The answer is
// shown only; each launcher proves the declaration again for itself.
func (d *applicationDirectory) declaresBox(ctx context.Context, app string) bool {
	reading := d.readPanel(ctx, app)
	return reading.Outcome == wire.OutcomePage && reading.Manifest != nil && reading.Manifest.Box != nil
}

// ownBoxProof holds the images that prove a kept box declaration; tests
// stand in for the release signature.
var ownBoxProof = holdPanelAdopterImages

// ownBoxView is the directory's registrations that declare a box, as one
// write left them: each app's stored registration snapshot, and the apps
// whose proof held since. A failed proof is read again at the next ask.
type ownBoxView struct {
	// from names the registrations the view was built from.
	from     string
	declared map[string]*panelAdopterSnapshot
	proven   sync.Map
}

// registersOwnBox reports whether app's own enabled registration keeps a
// Panel manifest that declares a box with its current release proof, as
// ReadPanel shows it. A registration that ended or that the person turned
// off declares none. It never takes the directory lock: the view the last
// write published names the registration, and the proof is read once per
// published registration.
func (d *applicationDirectory) registersOwnBox(ctx context.Context, app string) bool {
	if d == nil {
		return false
	}
	view := d.ownBoxes.Load()
	if view == nil || view.declared[app] == nil {
		return false
	}
	if proven, ok := view.proven.Load(app); ok {
		return proven.(bool)
	}
	proof, err := ownBoxProof(ctx, view.declared[app].file)
	proven := err == nil && proof.Recheck(ctx) == nil
	if err == nil {
		proof.Close()
	}
	if ctx.Err() != nil {
		return proven
	}
	if !proven {
		log.Printf("applications: the kept box declaration of %s has no current OA release proof, so its chats are ordinary chats", app)
		return false
	}
	view.proven.Store(app, true)
	return true
}

// registersOwnBoxLocked is registersOwnBox for a caller that holds the
// directory: it reads app's registration itself, and takes the proof answer
// of the published view while the registration snapshot is unchanged. A
// declared box whose proof could not be read is an error; a proof that was
// read and does not hold is no box.
func (d *applicationDirectory) registersOwnBoxLocked(ctx context.Context, app string) (bool, error) {
	if d == nil || !identity.ValidBoxApp(app) {
		return false, nil
	}
	v, _ := d.keptPanelLocked(app)
	if v == nil || v.Box == nil {
		return false, nil
	}
	snapshot := d.panelAdopterSnapshotLocked(ctx, app)
	if snapshot == nil {
		return false, errors.New("applications: the kept box registration did not read")
	}
	if view := d.ownBoxes.Load(); view != nil && sameAdopterSnapshot(view.declared[app], snapshot) {
		if proven, ok := view.proven.Load(app); ok {
			return proven.(bool), nil
		}
	}
	proof, err := ownBoxProof(ctx, snapshot.file)
	if err != nil {
		if errors.Is(err, oasetup.ErrImageUntrusted) {
			return false, nil
		}
		return false, err
	}
	defer proof.Close()
	return proof.Recheck(ctx) == nil, nil
}

func sameAdopterSnapshot(a, b *panelAdopterSnapshot) bool {
	return a != nil && b != nil && a.dir == b.dir && bytes.Equal(a.index, b.index) && bytes.Equal(a.record, b.record)
}

// publishOwnBoxesLocked replaces the view registersOwnBox reads with the
// enabled registrations whose kept Panel manifest declares a box. A proof
// answer carries over while its registration snapshot is unchanged. The
// caller holds the directory for writing.
func (d *applicationDirectory) publishOwnBoxesLocked() {
	var from strings.Builder
	if d.v3 != nil {
		names := make([]string, 0, len(d.v3.entries))
		for name := range d.v3.entries {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			e := d.v3.entries[name]
			fmt.Fprintf(&from, "%s\x00%s\x00%s\x00%s\x00", name, e.State, e.Revision, e.FileRevision)
		}
	}
	old := d.ownBoxes.Load()
	if old != nil && old.from == from.String() {
		return
	}
	next := &ownBoxView{from: from.String(), declared: map[string]*panelAdopterSnapshot{}}
	if d.v3 != nil {
		for name, entry := range d.v3.entries {
			if entry.State != "enabled" || !identity.ValidBoxApp(name) {
				continue
			}
			v, _ := d.keptPanelLocked(name)
			if v == nil || v.Box == nil {
				continue
			}
			snapshot := d.panelAdopterSnapshotLocked(context.Background(), name)
			if snapshot == nil {
				continue
			}
			next.declared[name] = snapshot
			if old == nil {
				continue
			}
			if sameAdopterSnapshot(old.declared[name], snapshot) {
				if proven, ok := old.proven.Load(name); ok {
					next.proven.Store(name, proven)
				}
			}
		}
	}
	d.ownBoxes.Store(next)
}

// appBoxPath is box.json under the runtime state folder state.
func appBoxPath(state string) string {
	return filepath.Join(state, "applications", appBoxFile)
}

type appBoxChoice struct {
	boxed  bool
	source wire.BoxSource
}

// appBoxSelection reads the person's choice without consulting any compiled
// declaration. The launcher owns the independent declaration proof.
func appBoxSelection(ctx context.Context, state string, app string) (appBoxChoice, error) {
	none := appBoxChoice{source: wire.BoxSourceNone}
	if !identity.ValidBoxApp(app) {
		return none, fmt.Errorf("box state: %q is not an application name", app)
	}
	if state == "" {
		return none, errors.New("box state: no runtime state folder")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	raw, err := localcas.ReadLimitContext(ctx, appBoxPath(state), appBoxFileLimit)
	if err != nil {
		return none, fmt.Errorf("box state: %w", err)
	}
	if raw == nil {
		return none, nil
	}
	choices, err := decodeAppBoxChoices(raw)
	if err != nil {
		return none, &appBoxUndecodable{err}
	}
	if boxed, chosen := choices[app]; chosen {
		return appBoxChoice{boxed: boxed, source: wire.BoxSourcePerson}, nil
	}
	return none, nil
}

func appBoxRefusal(outcome wire.Outcome, reason string) wire.ApplicationBox {
	return wire.ApplicationBox{Outcome: outcome, Source: wire.BoxSourceNone, Reason: reason}
}

// readBox answers ReadBox for the person's door. A record that cannot be
// read shows the declaration and writes one log line.
func (d *applicationDirectory) readBox(ctx context.Context, app string) wire.ApplicationBox {
	if !identity.ValidBoxApp(app) {
		return appBoxRefusal(wire.OutcomeInvalid, "application")
	}
	declared := d.declaresBox(ctx, app)
	if !d.lock(ctx) {
		return appBoxRefusal(wire.OutcomeUnavailable, "busy")
	}
	defer d.unlock()
	choices, _, err := d.readBoxChoicesLocked()
	if err != nil {
		d.reportBox(err)
		choices = nil
	}
	boxed, source := appBoxIn(choices, app, declared)
	return wire.ApplicationBox{Outcome: wire.OutcomePage, Application: app, Boxed: boxed, Source: source}
}

// setBox records the person's choice for app. A record that cannot be
// decoded is OA's own and is replaced, with one log line; a file that cannot
// be read changes nothing.
func (d *applicationDirectory) setBox(ctx context.Context, app string, boxed bool) wire.ApplicationBox {
	if !identity.ValidBoxApp(app) {
		return appBoxRefusal(wire.OutcomeInvalid, "application")
	}
	declared := d.declaresBox(ctx, app)
	if !d.lock(ctx) {
		return appBoxRefusal(wire.OutcomeUnavailable, "busy")
	}
	defer d.unlock()
	choices, base, err := d.readBoxChoicesLocked()
	var undecodable *appBoxUndecodable
	switch {
	case errors.As(err, &undecodable):
		d.reportBox(fmt.Errorf("box state: replacing an unreadable record: %w", err))
		choices = map[string]bool{}
	case err != nil:
		d.reportBox(err)
		return appBoxRefusal(wire.OutcomeUnavailable, "state")
	}
	if choices == nil {
		choices = map[string]bool{}
	}
	if _, known := choices[app]; !known && len(choices) >= maxAppBoxChoices {
		return appBoxRefusal(wire.OutcomeInvalid, "too_many")
	}
	choices[app] = boxed
	raw, err := json.Marshal(appBoxChoices{Apps: choices})
	if err != nil {
		return appBoxRefusal(wire.OutcomeUnavailable, "state")
	}
	if err := (cas.BoundedFileStore{MaxBytes: appBoxFileLimit}).WriteContext(ctx, filepath.Join(d.dir, appBoxFile), base, raw); err != nil {
		d.reportBox(fmt.Errorf("box state: %w", err))
		return appBoxRefusal(wire.OutcomeUnavailable, "state")
	}
	now, source := appBoxIn(choices, app, declared)
	return wire.ApplicationBox{Outcome: wire.OutcomeApplied, Application: app, Boxed: now, Source: source}
}

// appBoxUndecodable is a box.json whose bytes are not a valid record.
type appBoxUndecodable struct{ err error }

func (e *appBoxUndecodable) Error() string { return e.err.Error() }
func (e *appBoxUndecodable) Unwrap() error { return e.err }

// readBoxChoicesLocked reads box.json and its CAS base. A missing file is no
// choice. The caller holds the directory lock.
func (d *applicationDirectory) readBoxChoicesLocked() (map[string]bool, cas.Value, error) {
	value, err := (cas.BoundedFileStore{MaxBytes: appBoxFileLimit}).Read(filepath.Join(d.dir, appBoxFile))
	if err != nil {
		return nil, cas.Value{}, fmt.Errorf("box state: %w", err)
	}
	if value.Data == nil {
		return nil, value, nil
	}
	choices, err := decodeAppBoxChoices(value.Data)
	if err != nil {
		return nil, value, &appBoxUndecodable{err}
	}
	return choices, value, nil
}

func (d *applicationDirectory) reportBox(err error) {
	if d.connectReport != nil {
		d.connectReport(err)
	}
}

// personBoxCaller admits the person's door for the box state: an operator
// program of this account (the Panel or openabstractions), proven by the
// call's transport, outside every box. An app, an agent's program and a box
// are refused. No app boxes or unboxes another.
func (r *applicationsOperatorReceiver) personBoxCaller() bool {
	if r.call == nil {
		return false
	}
	peer, err := r.call.Peer()
	if err != nil || boxedPeer(peer) {
		return false
	}
	subject := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	d := r.host.directory
	return subject.Program != "" && subject.Account == d.owner && !identity.ValidOneBoxSubject(subject.Program) &&
		d.operator != nil && d.operator(subject.Program) && r.call.Recheck() == nil
}

func (r *applicationsOperatorReceiver) ReadBox(application string) (wire.ApplicationBox, error) {
	if !r.personBoxCaller() {
		return appBoxRefusal(wire.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.readBox(r.ctx, application), nil
}

func (r *applicationsOperatorReceiver) SetBox(application string, boxed bool) (wire.ApplicationBox, error) {
	if !r.personBoxCaller() {
		return appBoxRefusal(wire.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.setBox(r.ctx, application, boxed), nil
}
