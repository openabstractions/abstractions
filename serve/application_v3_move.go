package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An app moves its registration to another copy of its own program through
// the person's Keep (decisions/RULING-2026-11-28-adopters-declared-only.md,
// amendment A). An applications@3 Register from a self source whose program
// differs from a kept, enabled self entry's program answers applied with
// reason move_pending when the new copy passes applicationV3MoveAdmissible.
// The entry keeps serving its current program, and the runtime asks the
// person one Keep question naming the app and the new copy's folder
// (asks.ProgramReviewKey, cause move:pending). Keep re-points the entry to
// the new copy and carries its kept state: the enabled state and the Keep
// lineage that kept-class grants name, and every app:<name> rule, which
// names the app. Not now, an expired question and a restart change nothing.
// A later move request replaces a pending one and retires its question.
// Owner decision 7 of 2026-11-28: Keep carries silently only to the image
// OA's installer places; a move is the app's own request, so OA asks.

// applicationV3MovePending is the Register reason of a move the person has
// not answered yet.
const applicationV3MovePending = "move_pending"

// applicationV3MoveCause is the program review cause of a move question
// (asks catalogue programReviewMovePending).
const applicationV3MoveCause = "move:pending"

// applicationV3Move is one pending move request, held in memory: a restart
// drops it with its runtime-bound question, and the app's next registration
// from the new copy asks again.
type applicationV3Move struct {
	// revision is the entry revision the request was answered against.
	revision string
	title    string
	file     applicationV3ManifestFile
	// question is the id of the person's question, empty while it is asked.
	question string
	serial   uint64
	// declined marks a move the person answered Not now about as it is
	// removed (applicationV3MoveDeclined).
	declined bool
}

var applicationV3MoveSerial atomic.Uint64

// applicationV3MoveAdmissible reports that next may take over the kept
// registration once the person keeps it: both images carry a trusted
// signature from the same signer (an unsigned pin never moves), the title is
// the kept title, no starter-only declaration is dropped, and the manifest's
// declaration versions are not lower than the kept ones.
func applicationV3MoveAdmissible(kept, next applicationV3ManifestFile, keptTitle, nextTitle string) bool {
	if !kept.Source.signed() || !next.Source.signed() || !sameApplicationV3Continuity(kept, next) {
		return false
	}
	if keptTitle == "" || keptTitle != nextTitle || starterDeclarationsDropped(kept.Raw, next.Raw) {
		return false
	}
	return applicationV3VersionNotLower(kept.Raw, next.Raw)
}

// applicationV3VersionNotLower compares the manifest's declaration version
// (applications@N) and its offers' version (appmodel@N). A manifest that
// does not decode is no continuation.
func applicationV3VersionNotLower(kept, next []byte) bool {
	decode := func(raw []byte) *registrationwire.Manifest {
		current, _ := applicationV3RetainedManifest(raw)
		m, err := registrationwire.DecodeManifest(current)
		if err != nil {
			return nil
		}
		return m
	}
	before, after := decode(kept), decode(next)
	if before == nil || after == nil {
		return false
	}
	for _, pair := range [][3]string{{"applications", before.Version, after.Version}, {"appmodel", before.Offers.Version, after.Offers.Version}} {
		old, okOld := applicationV3DeclarationNumber(pair[1], pair[0])
		now, okNow := applicationV3DeclarationNumber(pair[2], pair[0])
		if !okOld || !okNow || now < old {
			return false
		}
	}
	return true
}

// applicationV3DeclarationNumber reads N from "<family>@N".
func applicationV3DeclarationNumber(version, family string) (int, bool) {
	digits, found := strings.CutPrefix(version, family+"@")
	n, err := strconv.Atoi(digits)
	return n, found && err == nil && n > 0 && strconv.Itoa(n) == digits
}

// applicationV3MoveDeclined is how long the person's Not now about one copy
// holds: its requests still answer move_pending and ask nothing, as a
// program's own start re-asks about a declined unsigned image at most once
// per unsignedAnnounceReask.
const applicationV3MoveDeclined = unsignedAnnounceReask

// applicationV3MoveCopy names one copy's move request: the app, the copy's
// file and its manifest.
func applicationV3MoveCopy(name string, f applicationV3ManifestFile) string {
	return name + "\x00" + f.Source.FileKey + "\x00" + f.Digest
}

// pendMoveLocked records the move request of name. An equal request keeps
// the pending one and its question; any other replaces it, and retire names
// the replaced question. A copy the person answered Not now about within
// applicationV3MoveDeclined changes nothing and asks nothing. The caller
// holds the directory lock.
func (d *applicationDirectory) pendMoveLocked(name, revision, title string, f applicationV3ManifestFile) (ask bool, retire string) {
	if d.moves == nil {
		d.moves = map[string]applicationV3Move{}
	}
	now := d.now()
	for copy, at := range d.movesDeclined {
		if since := now.Sub(at); since < 0 || since >= applicationV3MoveDeclined {
			delete(d.movesDeclined, copy)
		}
	}
	if _, declined := d.movesDeclined[applicationV3MoveCopy(name, f)]; declined {
		return false, ""
	}
	if m, ok := d.moves[name]; ok && m.revision == revision && m.title == title && sameApplicationV3Candidate(m.file, f) {
		return false, ""
	}
	retire = d.moves[name].question
	d.moves[name] = applicationV3Move{revision: revision, title: title, file: f, serial: applicationV3MoveSerial.Add(1)}
	d.notifyLocked()
	return true, retire
}

// pendingMove is name's pending move request.
func (d *applicationDirectory) pendingMove(ctx context.Context, name string) (applicationV3Move, bool) {
	if !d.lock(ctx) {
		return applicationV3Move{}, false
	}
	defer d.unlock()
	m, ok := d.moves[name]
	return m, ok
}

// changeMove applies edit to name's pending move when match selects it, and
// removes the move when edit returns false.
func (d *applicationDirectory) changeMove(ctx context.Context, name string, match func(applicationV3Move) bool, edit func(*applicationV3Move) bool) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	m, ok := d.moves[name]
	if !ok || !match(m) {
		return false
	}
	if edit == nil || !edit(&m) {
		if m.declined {
			if d.movesDeclined == nil {
				d.movesDeclined = map[string]time.Time{}
			}
			d.movesDeclined[applicationV3MoveCopy(name, m.file)] = d.now()
		}
		delete(d.moves, name)
		d.notifyLocked()
		return true
	}
	d.moves[name] = m
	return true
}

// askMove asks the person about name's pending move in the background, after
// retiring the question of the request it replaced.
func (k *selfRegisteredQuestions) askMove(name, retire string) {
	go func() {
		if retire != "" {
			if _, _, err := k.a.book.RetirePendingApplicationAuthorized(retire, func() error { return k.ctx.Err() }); err != nil {
				k.a.report(fmt.Errorf("asks: retiring the replaced move question of %s: %w", name, err))
			}
		}
		follow, err := k.moveQuestion(name)
		if err != nil {
			k.a.report(fmt.Errorf("asks: asking about moving %s: %w", name, err))
		}
		if follow != nil {
			follow()
		}
	}()
}

// moveQuestion admits the question about name's pending move and returns the
// follower that applies the person's answer, or nil when nothing is asked.
func (k *selfRegisteredQuestions) moveQuestion(name string) (func(), error) {
	d := k.d
	m, ok := d.pendingMove(k.ctx, name)
	if !ok || m.question != "" {
		return nil, nil
	}
	serial := func(p applicationV3Move) bool { return p.serial == m.serial }
	title := selfRegisteredTitle(wire.ApplicationDescriptor{Name: name, Title: m.title, Program: m.file.Source.Program})
	target := asks.ProgramReviewTarget{Program: m.file.Source.Program, Revision: m.revision, FileKey: m.file.Source.FileKey, Spec: m.file.Digest,
		Cause: applicationV3MoveCause, Supported: true, Title: title}
	slots, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{target}})
	if err != nil {
		d.changeMove(k.ctx, name, serial, nil)
		return nil, err
	}
	occurrence := slots["occurrence"]
	request, err := selfRegisteredRequestKey()
	if err != nil {
		d.changeMove(k.ctx, name, serial, nil)
		return nil, err
	}
	code := m.file.Source.Code
	publisher := asks.Publisher{Subject: code.Subject, Trusted: code.Trusted, Description: code.Description, OriginalName: code.OriginalName}
	record, outcome, err := k.a.book.AskApplicationFrom(selfRegistrationScope(k.a.scope, occurrence), k.a.display, request, asks.ProgramReviewKey, slots,
		listen.Seen{Why: "admitted by the runtime for an app's request to move its registration to another copy of its program"}, publisher)
	if err == nil && outcome != "pending" {
		err = fmt.Errorf("move question %s", outcome)
	}
	if err != nil {
		d.changeMove(k.ctx, name, serial, nil)
		return nil, err
	}
	if !d.changeMove(k.ctx, name, serial, func(p *applicationV3Move) bool { p.question = record.ID; return true }) {
		// A later request replaced this one while it was asked.
		_, _, err := k.a.book.RetirePendingApplicationAuthorized(record.ID, func() error { return k.ctx.Err() })
		return nil, err
	}
	decided := k.a.book.Decided(record.ID)
	asked := func(p applicationV3Move) bool { return p.question == record.ID }
	return func() {
		select {
		case <-k.ctx.Done():
			return
		case <-decided:
		}
		answered, found, err := k.a.book.ApplicationRecord(record.ID)
		person := err == nil && found && !answered.Pending() && answered.Key == asks.ProgramReviewKey && answered.AskerProgram == "" &&
			answered.AnsweredBy == asks.AnsweredByOperator && answered.About == occurrence
		if !person || answered.Option != "keep" {
			// Not now, an expired or retired question and an answer from
			// anyone but the person change nothing. The person's Not now
			// holds that copy's requests for applicationV3MoveDeclined.
			d.changeMove(k.ctx, name, asked, func(p *applicationV3Move) bool { p.declined = person && answered.Option == "not_now"; return false })
			return
		}
		if err := d.keepApplicationV3Move(k.ctx, name, record.ID); err != nil {
			d.changeMove(k.ctx, name, asked, nil)
			k.a.report(fmt.Errorf("asks: moving %s to the program the person kept: %w", name, err))
		}
	}, nil
}

var errApplicationV3MoveChanged = errors.New("applications: the registration or the moved program changed after the question")

// recaptureApplicationV3Move opens the moved program again and requires the
// image the question named: the same file, signature verdict, manifest and
// Panel manifest. verdict, when not nil, replaces the signature verdict read
// from the reopened image (moveVerdict).
func recaptureApplicationV3Move(ctx context.Context, f applicationV3ManifestFile, verdict func(*heldApplicationManifest)) (activationImageHold, error) {
	held, err := openSignedApplicationManifest(ctx, fileid.Self, f.Source.Program)
	if err != nil {
		return nil, err
	}
	if verdict != nil {
		verdict(held)
	}
	if !heldSigned(held) || identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)) != f.Source.Program || applicationV3HeldKey(held) != f.Source.FileKey ||
		held.Code != f.Source.Code || held.Proof != f.Source.Proof || !bytes.Equal(held.Bytes, f.Raw) || !bytes.Equal(held.Panel, f.Panel) {
		return nil, errors.Join(errApplicationV3MoveChanged, held.Close())
	}
	return held, nil
}

// keepApplicationV3Move applies the person's Keep of name's pending move
// question. Under a fresh hold on the moved image it rechecks every move
// condition against the current entry, then re-points the entry to the new
// copy. The entry keeps its state and Keep lineage; the old revision's
// mediation closes.
func (d *applicationDirectory) keepApplicationV3Move(ctx context.Context, name, question string) error {
	// A kept move rewrites the registration: the call returns once the
	// inbox recheck retired what it refuses (ruling 2026-11-28,
	// agent-admission-reuse, 4).
	defer d.settleAgentAdmissionChange(ctx)()
	m, ok := d.pendingMove(ctx, name)
	if !ok || m.question != question {
		return errApplicationV3MoveChanged
	}
	var held activationImageHold
	var err error
	if d.programKeepImage != nil {
		held, err = d.programKeepImage(ctx, m.file.Source)
	} else {
		held, err = recaptureApplicationV3Move(ctx, m.file, d.moveVerdict)
	}
	if err != nil {
		return err
	}
	defer held.Close()
	f := m.file
	f.Verified = registrationTime(d.now())
	encoded, err := json.Marshal(f)
	if err != nil || len(encoded) > applicationV3ManifestFileLimit {
		return errors.New("applications@3: manifest file capacity")
	}
	if err := held.Recheck(ctx); err != nil {
		return err
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	changed, obsolete := false, ""
	err = d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		e, exists := d.v3.entries[name]
		kept := d.v3.files[name]
		current, pending := d.moves[name]
		if !pending || current.question != question || current.revision != m.revision || !sameApplicationV3Candidate(current.file, m.file) ||
			!exists || e.Revision != m.revision || e.Source != "self" || e.State != "enabled" ||
			kept.Source.sameProgram(f.Source) || !applicationV3MoveAdmissible(kept, f, d.descriptors[name].Title, m.title) {
			return errApplicationV3MoveChanged
		}
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, d.v3.filePath(revision), store.Value{}, encoded); err != nil {
			return err
		}
		obsolete = e.Revision
		old := e.FileRevision
		if e.KeepIdentity == "" {
			e.KeepIdentity = old
		}
		e.Revision, e.FileRevision, e.FileHash, e.Question = revision, revision, applicationV3Hash(encoded), ""
		e.OwnKeep = ownRegistrationKeep{Question: question, RequestedRevision: m.revision, CommittedRevision: revision}
		// A signed entry holds no installer receipt; a receipt names an
		// installer's decision about another image.
		e.KeepReceipt = installerKeepReceipt{}
		entries := maps.Clone(d.v3.entries)
		entries[name] = e
		if err := d.v3.persistLocked(ctx, entries); err != nil {
			return err
		}
		changed = true
		d.v3.files[name] = f
		delete(d.moves, name)
		_ = os.Remove(d.v3.filePath(old))
		return d.projectApplicationV3Locked(legacy)
	})
	if changed {
		d.generations[name]++
		d.notifyLocked()
	}
	d.unlock()
	if changed && d.v3Changed != nil {
		d.v3Changed(name, obsolete)
	}
	return err
}
