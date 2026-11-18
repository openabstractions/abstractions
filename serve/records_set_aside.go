package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// OA repairs its own records (CLAUDE.md). A record a store cannot read is
// moved into the set-aside folder beside that store, with one log line and
// one Activity line, and the store serves every other record. A set-aside
// record is out of its store's index: nothing reads it, so it grants nothing.
// Its bytes are kept unchanged and never deleted. Each start offers every
// set-aside record back to its store, which takes it again once the running
// version reads it (registry_v3_set_aside.go, applications_set_aside.go).

// The runtime log events the Panel's Activity reads (monitor
// activity_elevated.go).
const (
	recordSetAsideEvent  = "records.set_aside"
	recordRestoredEvent  = "records.restored"
	setAsideMetaFile     = "set-aside.json"
	setAsideFolderSuffix = ".set-aside"
)

// setAsideMeta describes one set-aside item: what it was, why it was set
// aside, and what it held back. A hold keeps a negative fact of the record
// (a disabled or removed entry) in force while the record is set aside.
type setAsideMeta struct {
	Kind         string   `json:"kind"`
	Name         string   `json:"name,omitempty"`
	Reason       string   `json:"reason"`
	At           string   `json:"at"`
	HoldNames    []string `json:"hold_names,omitempty"`
	HoldPrograms []string `json:"hold_programs,omitempty"`
	HoldImports  bool     `json:"hold_imports,omitempty"`
	Missing      []string `json:"missing,omitempty"`
}

// setAsideNote is the callback a store reports each set-aside or restored
// record to: one log line and, when the runtime supplies a sink, one Activity
// line.
type setAsideNote func(store, record, reason string, restored bool)

// setAsideFolder is the set-aside folder beside store.
func setAsideFolder(store string) string {
	return filepath.Clean(store) + setAsideFolderSuffix
}

var setAsideUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// setAsideItem moves files (source paths) into a new item folder under
// folder, beside meta and the written files (such as the item's own store
// index). A source that is already gone is listed as missing. A file that
// cannot be moved stays where it is and the item is not written, so the
// caller keeps the record in its store's view and reports the error.
func setAsideItem(folder string, meta setAsideMeta, written map[string][]byte, files []string) (string, error) {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	name := meta.Kind
	if meta.Name != "" {
		name += "-" + meta.Name
	}
	name = strings.Trim(setAsideUnsafe.ReplaceAllString(name, "_"), "_")
	if len(name) > 80 {
		name = name[:80]
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	var item string
	for n := 0; ; n++ {
		if n >= 1000 {
			return "", errors.New("set aside: no free item name")
		}
		candidate := filepath.Join(folder, stamp+"-"+name)
		if n > 0 {
			candidate = fmt.Sprintf("%s-%d", candidate, n)
		}
		if err := os.Mkdir(candidate, 0o700); err == nil {
			item = candidate
			break
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	meta.At = time.Now().UTC().Format(time.RFC3339Nano)
	for _, source := range files {
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			meta.Missing = append(meta.Missing, filepath.Base(source))
		}
	}
	undo := func(moved []string) {
		for _, m := range moved {
			//unchecked: best-effort return of a file whose item could not be completed
			os.Rename(filepath.Join(item, filepath.Base(m)), m)
		}
		for name := range written {
			//unchecked: best-effort removal of the incomplete item's own files
			os.Remove(filepath.Join(item, filepath.Base(name)))
		}
		//unchecked: as above
		os.Remove(filepath.Join(item, setAsideMetaFile))
		//unchecked: best-effort removal of the incomplete, now empty item folder
		os.Remove(item)
	}
	// The meta, with the holds it keeps, is on disk before any record file
	// moves, so a record never leaves its store without its holds.
	b, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	written = maps.Clone(written)
	if written == nil {
		written = map[string][]byte{}
	}
	written[setAsideMetaFile] = b
	for _, name := range slices.Sorted(maps.Keys(written)) {
		if err := writeSynced(filepath.Join(item, filepath.Base(name)), written[name]); err != nil {
			undo(nil)
			return "", err
		}
	}
	var moved []string
	for _, source := range files {
		if slices.Contains(meta.Missing, filepath.Base(source)) {
			continue
		}
		if err := os.Rename(source, filepath.Join(item, filepath.Base(source))); err != nil {
			undo(moved)
			return "", err
		}
		moved = append(moved, source)
	}
	return item, nil
}

func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// setAsideItems lists the item folders under folder, oldest first, with their
// meta. An item whose meta cannot be read holds every import and the names
// its own index lists, so a damaged meta never frees what it held.
func setAsideItems(folder string) ([]string, []setAsideMeta) {
	items, metas, _ := readSetAsideItems(folder)
	return items, metas
}

func readSetAsideItems(folder string) ([]string, []setAsideMeta, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Lstat(folder); errors.Is(statErr, os.ErrNotExist) {
				return nil, nil, nil
			}
		}
		return nil, nil, err
	}
	var items []string
	var metas []setAsideMeta
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		item := filepath.Join(folder, e.Name())
		var meta setAsideMeta
		b, err := readBounded(filepath.Join(item, setAsideMetaFile), 64<<10)
		if err != nil || json.Unmarshal(b, &meta) != nil || meta.Kind == "" {
			meta = setAsideMeta{Kind: "unknown", Reason: "its description could not be read", HoldImports: true,
				HoldNames: slices.Sorted(maps.Keys(registryLenientNames(filepath.Join(item, "index.json"))))}
		}
		items = append(items, item)
		metas = append(metas, meta)
	}
	return items, metas, nil
}

// setAsideFiles lists the record files an item holds: every regular file but
// its meta and index.
func setAsideFiles(item string) []string {
	entries, err := os.ReadDir(item)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == setAsideMetaFile || e.Name() == "index.json" {
			continue
		}
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// closeSetAsideItem removes a restored item's meta, its written files and its
// folder. Its record files have already moved back to their store.
func closeSetAsideItem(item string, written ...string) {
	for _, name := range append([]string{"index.json"}, written...) {
		//unchecked: a leftover index reads as missing records and is not restored again
		os.Remove(filepath.Join(item, name))
	}
	if left := setAsideFiles(item); len(left) > 0 {
		// A file the record did not name stays, kept with no holds.
		b, _ := json.Marshal(setAsideMeta{Kind: "file", Reason: "left behind when its record came back", At: time.Now().UTC().Format(time.RFC3339Nano)})
		//unchecked: a meta that cannot be replaced keeps the record's own holds, the safe side
		os.WriteFile(filepath.Join(item, setAsideMetaFile), b, 0o600)
		return
	}
	//unchecked: an item whose meta stays is listed with its holds; the next start tries again
	os.Remove(filepath.Join(item, setAsideMetaFile))
	//unchecked: a folder that still holds a file stays
	os.Remove(item)
}

func setAsideWords(restored bool) (event, msg string) {
	if restored {
		return recordRestoredEvent, "Took back a record it had set aside"
	}
	return recordSetAsideEvent, "Set aside a record OpenAbstractions couldn't read"
}

// setAsideLogLine writes one runtime log line for a set-aside or restored
// record.
func setAsideLogLine(store, record, reason string, restored bool) {
	_, msg := setAsideWords(restored)
	complain(fmt.Sprintf("%s: %s: %s (%s)", store, msg, record, reason))
}

// setAsideActivity writes one Activity record per set-aside or restored
// record to the runtime's own log.
func setAsideActivity(sink logstore.Sink, report func(error)) setAsideNote {
	return func(store, record, reason string, restored bool) {
		if sink == nil {
			return
		}
		event, msg := setAsideWords(restored)
		if err := sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: msg,
			Attrs: map[string]string{"oa_event": event, "store": store, "record": record, "reason": reason}}); err != nil && report != nil {
			report(err)
		}
	}
}

// setAsideNotes reports set-aside records of one owner: the log line at
// once, the Activity line once the runtime supplies its log (use), in order.
type setAsideNotes struct {
	mu       sync.Mutex
	activity setAsideNote
	pending  [][4]string
}

func (n *setAsideNotes) note(store, record, reason string, restored bool) {
	setAsideLogLine(store, record, reason, restored)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.activity != nil {
		n.activity(store, record, reason, restored)
		return
	}
	if len(n.pending) < 256 {
		flag := ""
		if restored {
			flag = "restored"
		}
		n.pending = append(n.pending, [4]string{store, record, reason, flag})
	}
}

// use sets the Activity writer and writes every note made before it.
func (n *setAsideNotes) use(activity setAsideNote) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.activity = activity
	for _, p := range n.pending {
		activity(p[0], p[1], p[2], p[3] == "restored")
	}
	n.pending = nil
}
