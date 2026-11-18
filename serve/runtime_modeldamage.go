package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// A model whose plain file a load proved damaged (MarkPlainDamaged) is told
// to the person once per damage: a file OA downloaded is fetched again to
// a new file, and the damaged file stays until the new one is proven; a
// file OA did not download names what the person can do. Each notice told
// leaves a marker under the runtime's state, so a restart repeats none.

// damagedModel is one damaged plain copy the catalogue records.
type damagedModel struct {
	object string
	size   int64
	path   string
	// own is a file OA downloaded: no app reads it by path.
	own bool
	// key names this damage: the object, the path and the file's identity.
	key string
}

// damagedModels lists the damaged plain files in the catalogue, each once
// under its first name: another name of a file is the same damage.
func damagedModels(c *modelpack.Catalogue) ([]damagedModel, error) {
	entries, err := c.Entries()
	if err != nil {
		return nil, err
	}
	var out []damagedModel
	for _, e := range entries {
		files := map[string]bool{}
		for _, r := range e.Representations {
			file := r.Identity
			if i := strings.LastIndexByte(file, ':'); i > 0 {
				file = file[:i]
			}
			if r.Kind != modelpack.KindPlain || !r.Damaged || files[file] {
				continue
			}
			files[file] = true
			sum := sha256.Sum256([]byte(e.Object + "\x00" + filepath.Clean(r.Path) + "\x00" + r.Identity))
			out = append(out, damagedModel{object: e.Object, size: e.Length, path: r.Path, own: !e.PathReaders, key: hex.EncodeToString(sum[:])})
		}
	}
	return out, nil
}

// damageNotice is the notification for d under name; refetching says OA
// downloads it again.
func damageNotice(d damagedModel, name string, refetching bool) askwire.NotificationRequest {
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(d.path), filepath.Ext(d.path))
	}
	body := name + " is damaged on disk. Download it again or replace the file."
	if refetching {
		body = name + " was damaged on disk. OpenAbstractions is downloading it again."
	}
	until := time.Now().UnixMilli() + asks.MaxChoiceReplayMilliseconds
	ref := askwire.RequestRef{Key: "oa-model-damaged-" + d.key[:32], ReplayUntilMs: until}
	if !refetching {
		ref.Key += "-plain"
	}
	return askwire.NotificationRequest{RequestRef: ref, ExpiresMs: until, Title: "A model is damaged", Body: body, Tag: ref.Key,
		Delivery: askwire.NotificationDeliveryNow, Actions: []askwire.NotificationAction{}}
}

// The markers' contents: which notice of a damage was told.
const (
	toldRefetch = "fetch"
	toldPlain   = "plain"
)

// modelDamage tells each damage once and downloads OA's own damaged models
// again.
type modelDamage struct {
	// told is the folder of markers of the damage already told.
	told string
	// notify posts a notification through the runtime's asks book.
	notify func(context.Context, askwire.NotificationRequest) error
	// refetch starts or reads the new download of d; nil downloads nothing.
	// bound is the new download a pass started for d before, from its
	// marker; it answers the new one when it started one.
	refetch func(ctx context.Context, d damagedModel, bound string) (state refetchState, name, op string, err error)
	logf    func(string, ...any)
	// records are the span records that say which files a fill proved on
	// this computer; without them no damaged file is replaced.
	records *modelfiles.SpanRecords
	// mu keeps one pass at a time.
	mu sync.Mutex
	// seen is the damage of the catalogue as the last pass left it.
	seen string
	// passes counts the passes ended.
	passes atomic.Int64
	// beforePass, when set, runs as each pass begins; a test holds a pass
	// with it.
	beforePass func()
}

// damageRecords is the damage c records: each damaged model's entry with
// all its files. A pass that changes nothing leaves it as it was.
func damageRecords(c *modelpack.Catalogue) (string, error) {
	entries, err := c.Entries()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, e := range entries {
		if !slices.ContainsFunc(e.Representations, func(r modelpack.Representation) bool { return r.Damaged }) {
			continue
		}
		fmt.Fprintf(h, "%s\x00%t\x00", e.Object, e.PathReaders)
		for _, r := range e.Representations {
			fmt.Fprintf(h, "%s\x00%s\x00%s\x00%t\x00", r.Kind, r.Path, r.Identity, r.Damaged)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// passOnChange runs a pass when the damage c records changed since the last
// pass ended. A pass's own catalogue writes start no other pass.
func (m *modelDamage) passOnChange(ctx context.Context, c *modelpack.Catalogue) bool {
	if m == nil || c == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if now, err := damageRecords(c); err == nil && now == m.seen {
		return false
	}
	m.passLocked(ctx, c)
	return true
}

// pass repairs and tells every damage of c. A damaged file of OA's own
// whose new download is proven is removed; one without is downloaded
// again. The person is told once that OA downloads it again, and once
// more, in the plain words, when no new download runs: none could start,
// or the new one failed. A download the person cancelled tells nothing.
func (m *modelDamage) pass(ctx context.Context, c *modelpack.Catalogue) {
	if m == nil || c == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passLocked(ctx, c)
}

// passLocked is pass with m.mu held.
func (m *modelDamage) passLocked(ctx context.Context, c *modelpack.Catalogue) {
	defer m.passes.Add(1)
	if m.beforePass != nil {
		m.beforePass()
	}
	defer func() {
		if seen, err := damageRecords(c); err == nil {
			m.seen = seen
		}
	}()
	damaged, err := damagedModels(c)
	if err != nil {
		m.logf("runtime: model damage: the catalogue could not be read: %v", err)
		return
	}
	for _, d := range damaged {
		noRoom := false
		if d.own {
			removed, err := c.RetireDamaged(d.object, m.records)
			if err != nil {
				m.logf("runtime: model damage: the damaged file of %s was not retired: %v", d.object, err)
			}
			noRoom = errors.Is(err, modelpack.ErrNoRoomForName)
			if len(removed) > 0 && err == nil {
				// A name in use, or a file with names the catalogue does
				// not record, keeps the damage and its notes until a later
				// pass replaces them.
				if !c.Damaged(d.object) {
					m.logf("runtime: model damage: %s is repaired; its new download replaces %s", d.object, d.path)
					m.forget(d.key)
				}
				continue
			}
		}
		state, name := refetchNone, ""
		if noRoom {
			// The new download is here; a name of the model still leads to
			// the damaged file, and its volume has no room for a copy.
			state = refetchFailed
		} else if d.own && m.refetch != nil {
			binding := filepath.Join(m.told, d.key+".download")
			bound := m.readNote(ctx, binding)
			var op string
			if state, name, op, err = m.refetch(ctx, d, bound); err != nil {
				m.logf("runtime: model damage: %s is not downloaded again: %v", d.object, err)
			}
			if op != "" && op != bound {
				if err := m.writeNote(binding, op); err != nil {
					m.logf("runtime: model damage: the new download %s of %s was not recorded: %v", op, d.object, err)
				}
			}
		}
		if state == refetchCancelled {
			m.logf("runtime: model damage: the person cancelled the new download of %s; it is not started again", d.object)
		}
		marker := filepath.Join(m.told, d.key)
		said := m.readNote(ctx, marker)
		var tell string
		switch {
		case said == "" && state == refetchRunning:
			tell = toldRefetch
		case said == "" && state != refetchCancelled:
			tell = toldPlain
		case said == toldRefetch && state == refetchFailed:
			tell = toldPlain
		}
		if tell == "" || m.notify == nil {
			continue
		}
		q := damageNotice(d, name, tell == toldRefetch)
		if !asks.ValidNotificationRequest(q) {
			m.logf("runtime: model damage: the notification of %s is invalid", d.object)
			continue
		}
		if err := m.notify(ctx, q); err != nil {
			m.logf("runtime: model damage: %s was not told: %v", d.object, err)
			continue
		}
		m.logf("runtime: model damage: %s at %s is damaged; told the person (%s)", d.object, d.path, tell)
		if err := m.writeNote(marker, tell); err != nil {
			m.logf("runtime: model damage: the marker of %s was not written: %v", d.object, err)
		}
	}
}

// damageNoteLimit bounds one note: a told marker or a download's operation id.
const damageNoteLimit = 4 << 10

// damageNotes is the folder of the runtime's damage notes under its state
// folder: what it told the person and which download it started.
func damageNotes(state string) string {
	return filepath.Join(state, "model-damage")
}

// readNote reads one note. A note that is missing or unreadable reads as
// none; an unreadable one writes a log line.
func (m *modelDamage) readNote(ctx context.Context, path string) string {
	b, err := cas.ReadLimitContext(ctx, path, damageNoteLimit)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, cas.ErrNoValue) {
			m.logf("runtime: model damage: the note %s is not read and counts as none: %v", path, err)
		}
		return ""
	}
	return strings.TrimSpace(string(b))
}

// forget removes the notes of the damage key names, and their lock files,
// once it is repaired.
func (m *modelDamage) forget(key string) {
	for _, n := range []string{key, key + ".lock", key + ".download", key + ".download.lock"} {
		p := filepath.Join(m.told, n)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.logf("runtime: model damage: the note %s stays: %v", p, err)
		}
	}
}

// oldDamageNote matches the name of a note earlier builds wrote into the
// model store's damage-told folder: a key, a key's download, or a write of
// one in progress.
var oldDamageNote = regexp.MustCompile(`^[0-9a-f]{64}(\.download)?([.~-].*)?$`)

// removeOldDamageNotes removes the damage-told folder earlier builds kept
// in the model store at store: the notes they wrote, then the folder when
// nothing else is in it. A link is never followed, and a file of another
// name stays.
func removeOldDamageNotes(store string, logf func(string, ...any)) {
	dir := filepath.Join(store, "damage-told")
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		logf("runtime: model damage: the old notes folder %s stays: %v", dir, err)
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !oldDamageNote.MatchString(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			logf("runtime: model damage: the old note %s stays: %v", e.Name(), err)
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		logf("runtime: model damage: the old notes folder %s stays: %v", dir, err)
	}
}

// writeNote replaces one note with value.
func (m *modelDamage) writeNote(path, value string) error {
	if err := os.MkdirAll(m.told, 0o700); err != nil {
		return err
	}
	return cas.ReplaceLimit(path, damageNoteLimit, []byte(value+"\n"))
}

// askNotifier posts q from the runtime itself through its asks book.
func (a *runtimeAsks) askNotifier() func(context.Context, askwire.NotificationRequest) error {
	if a == nil || a.book == nil {
		return nil
	}
	return func(ctx context.Context, q askwire.NotificationRequest) error {
		program := a.rights.self().Program
		_, _, err := a.book.PostNotificationFrom(a.scope, program, q, listen.Seen{Why: "damaged model"}, asks.Publisher{},
			func() error { return a.notificationBlocked(ctx, program) })
		return err
	}
}
