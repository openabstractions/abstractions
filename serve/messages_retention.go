package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// recordRemoval names one file a retention pass removed: a message's expired
// record, an expiry page, a stale lock file or a killed writer's staged file.
type recordRemoval struct {
	Kind, Key, Name string
}

// messageRetainedPages bounds the expiry chain a pass walks. The chain holds
// only pages with an unexpired or unsettled entry.
const messageRetainedPages = 1 << 16

// messageRecordFolders are the message store folders a pass removes from.
var messageRecordFolders = []string{"keys", "states", "ids", "expiry"}

// collectRetained runs one retention pass over the message store (STO-T1
// class tmp). A message's expired record goes when all of these hold:
//
//   - its record is a body-free tombstone (messages-expired@1): the message
//     expired and its body is gone;
//   - its delivery report reached the sender's events, or it owes none;
//   - its message and startup audit lines were written, or it has none;
//   - no reachable expiry page lists it unsettled;
//   - the longest message lifetime and then grace have passed since it
//     expired; every message that could name it as a question, reply or
//     cancellation has expired by then.
//
// The pass removes the tombstone's state, wake and id files and then the
// tombstone, each under its own CAS lock, and the lock files beside them. A
// side file that stays keeps the tombstone. Expiry pages the chain no longer
// reaches, lock files whose record is gone and staged files killed writers
// left more than grace ago go too. Forwarding records stay
// (RETENTION-FORWARD-RECORDS). A live record, an unexpired
// one, an unread or undelivered one and a held lock are never candidates.
func (s *messageStore) collectRetained(ctx context.Context, now time.Time, grace time.Duration) ([]recordRemoval, error) {
	if grace <= 0 || now.IsZero() {
		return nil, errors.New("messages retention: positive grace and clock required")
	}
	folders := map[string]string{}
	for _, name := range messageRecordFolders {
		folder, err := recordFolder(ctx, filepath.Join(s.dir, name))
		if err != nil {
			return nil, fmt.Errorf("messages retention: %s: %w", name, err)
		}
		if folder == "" {
			return nil, nil
		}
		folders[name] = folder
	}
	var removed []recordRemoval
	var problems []error
	// Conversation counters and chat epochs also age on the normal
	// retention owner's pass, even when no new message can drive expiry.
	for shard := range 256 {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(problems, err)...)
		}
		if err := s.sweepMessageLoopShard(ctx, fmt.Sprintf("%02x", shard)); err != nil {
			problems = append(problems, err)
		}
	}
	// Staged files go first: cas.Sweep takes each record's lock, and a
	// record removed later in this pass takes its lock file with it.
	for _, name := range messageRecordFolders {
		staged, err := sweepStagedRecords(ctx, folders[name], now, grace, true)
		for _, target := range sortedKeys(staged) {
			removed = append(removed, recordRemoval{Kind: "staged", Key: target, Name: filepath.Join(name, target)})
		}
		if err != nil {
			problems = append(problems, err)
		}
	}
	pages, err := s.collectExpiryPages(ctx, folders["expiry"], now, grace)
	removed = append(removed, pages...)
	if err != nil {
		problems = append(problems, err)
	}
	markers, err := s.collectLauncherMarkers(ctx, folders, now, grace)
	removed = append(removed, markers...)
	if err != nil {
		problems = append(problems, err)
	}
	tombstones, err := s.collectTombstones(ctx, folders, now, grace)
	removed = append(removed, tombstones...)
	if err != nil {
		problems = append(problems, err)
	}
	for _, name := range messageRecordFolders {
		locks, err := collectStaleLocks(ctx, folders[name], now, grace)
		removed = append(removed, locks...)
		if err != nil {
			problems = append(problems, err)
		}
	}
	return removed, errors.Join(problems...)
}

// expiryChain walks the expiry pages reachable from head. It returns the
// reachable page tokens and every entry they hold that is not yet settled.
func (s *messageStore) expiryChain(ctx context.Context, folder string) (map[string]bool, map[string]bool, error) {
	pages, unsettled := map[string]bool{}, map[string]bool{}
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(folder, "head.json"), 4096)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	h, err := readMessageExpiryHead(raw)
	if err != nil {
		return nil, nil, err
	}
	for _, token := range []string{h.Page, h.Last} {
		if token != "" {
			pages[token] = true
		}
	}
	walked := map[string]bool{}
	for token := h.First; token != ""; {
		if walked[token] || len(walked) >= messageRetainedPages {
			return nil, nil, errors.New("messages retention: expiry chain does not end")
		}
		walked[token], pages[token] = true, true
		raw, err := cas.ReadLimitContext(ctx, filepath.Join(folder, token+".json"), 128<<10)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		if raw == nil {
			return nil, nil, errors.New("messages retention: reachable expiry page missing")
		}
		p, err := readMessageExpiryPage(raw)
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range p.Entries {
			if !ref.Expired {
				unsettled[ref.Key+"\x00"+ref.Token] = true
			}
		}
		token = p.Next
	}
	return pages, unsettled, nil
}

// collectExpiryPages removes the expiry pages the chain no longer reaches and
// whose every entry is settled and past the retention bound. It lists the
// pages and walks the chain under the head's lock, which every page creation
// and chain advance also holds, and removes after releasing it. A page the
// chain did not reach then is never linked later: a tail links only a page
// it creates under a fresh token.
func (s *messageStore) collectExpiryPages(ctx context.Context, folder string, now time.Time, grace time.Duration) ([]recordRemoval, error) {
	head := filepath.Join(folder, "head.json")
	release, held, err := lockRecord(ctx, head)
	if err != nil || held {
		return nil, err
	}
	reachable, _, err := s.expiryChain(ctx, folder)
	if err != nil {
		release()
		return nil, err
	}
	entries, err := plainRecordEntries(folder)
	release()
	if err != nil {
		return nil, err
	}
	var removed []recordRemoval
	var problems []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(problems, err)...)
		}
		token, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !oasetup.AgentHex(token, 24) || reachable[token] {
			continue
		}
		settled := func(raw []byte) bool {
			p, err := readMessageExpiryPage(raw)
			if err != nil {
				return false
			}
			for _, ref := range p.Entries {
				if !ref.Expired || !messageRetentionPassed(ref.ExpiresUnixMs, now, grace) {
					return false
				}
			}
			return true
		}
		gone, err := removeRecordFile(ctx, filepath.Join(folder, entry.Name()), 128<<10, settled)
		if err != nil {
			problems = append(problems, err)
		}
		if gone {
			removed = append(removed, recordRemoval{Kind: "message_expiry_page", Key: token, Name: filepath.Join("expiry", entry.Name())})
		}
	}
	return removed, errors.Join(problems...)
}

// messageRetentionPassed reports whether the longest message lifetime and
// then grace have passed since a message expired.
func messageRetentionPassed(expiresMs int64, now time.Time, grace time.Duration) bool {
	if expiresMs <= 0 {
		return false
	}
	end := time.UnixMilli(expiresMs).Add(time.Duration(messageSendLifetimeMs) * time.Millisecond).Add(grace)
	return !now.Before(end)
}

// messageTombstoneSettled reports whether an expired record owes nothing more:
// its delivery report is in the sender's events or none is owed, and its
// audit lines were written or it has none.
func messageTombstoneSettled(t messageExpiredRecord) bool {
	if t.Profile != "messages-expired@1" || !oasetup.AgentHex(t.Token, 24) {
		return false
	}
	if t.Delivery == nil {
		if !t.Alias && !t.Control {
			return false
		}
	} else if t.Delivery.State == msg.DeliveryQueued || !t.Delivery.Reported {
		return false
	}
	return (t.Audit == nil || t.AuditDone) && !messageStartAuditPending(t.Audit, t.Start)
}

// collectTombstones removes settled expired records past their retention,
// with their side files.
func (s *messageStore) collectTombstones(ctx context.Context, folders map[string]string, now time.Time, grace time.Duration) ([]recordRemoval, error) {
	_, unsettled, err := s.expiryChain(ctx, folders["expiry"])
	if err != nil {
		return nil, err
	}
	entries, err := plainRecordEntries(folders["keys"])
	if err != nil {
		return nil, err
	}
	var removed []recordRemoval
	var problems []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(problems, err)...)
		}
		key, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !oasetup.AgentHex(key, 32) {
			continue
		}
		gone, err := s.removeTombstone(ctx, folders, key, unsettled, now, grace)
		if err != nil {
			problems = append(problems, fmt.Errorf("messages retention: %s: %w", key, err))
		}
		if gone {
			removed = append(removed, recordRemoval{Kind: "message", Key: key, Name: filepath.Join("keys", entry.Name())})
		}
	}
	return removed, errors.Join(problems...)
}

// removeTombstone removes one expired record and its side files when it is a
// retention candidate. Side files go first: a record whose side files are
// gone stays a valid tombstone, and a later pass removes it.
func (s *messageStore) removeTombstone(ctx context.Context, folders map[string]string, key string, unsettled map[string]bool, now time.Time, grace time.Duration) (bool, error) {
	recordPath := filepath.Join(folders["keys"], key+".json")
	observed, err := cas.ReadLimitContext(ctx, recordPath, messageRecordLimit)
	if err != nil || observed == nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return false, err
	}
	var profile struct{ Profile string }
	if json.Unmarshal(observed, &profile) != nil || profile.Profile != "messages-expired@1" {
		return false, nil
	}
	var t messageExpiredRecord
	if err := messageStoredJSON(observed, &t); err != nil {
		return false, nil
	}
	if messageStartAuditPending(t.Audit, t.Start) {
		// Old indexes could already call this record settled, including
		// ones whose expiry page has been detached and removed.
		record, err := s.readRecord(ctx, key)
		if err == nil && record != nil && record.Token == t.Token {
			s.queueLegacyMessageStart(key, record)
		}
		return false, err
	}
	if !messageTombstoneSettled(t) || !messageRetentionPassed(t.ExpiresUnixMs, now, grace) || unsettled[key+"\x00"+t.Token] {
		return false, nil
	}
	// The store's own reading must accept the record it removes.
	if record, err := s.readRecord(ctx, key); err != nil || record == nil || record.Token != t.Token || record.Profile != "messages-expired@1" {
		return false, err
	}
	unchanged := func([]byte) bool {
		current, err := cas.ReadLimitContext(ctx, recordPath, messageRecordLimit)
		return err == nil && bytes.Equal(current, observed)
	}
	// A side file left in place keeps the record: recovery rebuilds a missing
	// record from its state file (recordForPointer), and a later pass
	// removes both.
	for _, name := range []string{key + "-" + t.Token + ".json", key + "-" + t.Token + "-wake.json", key + "-" + t.Token + "-shown.json", key + "-" + t.Token + "-notice.json", key + "-" + t.Token + messageReleaseNoticeSuffix, key + "-" + t.Token + messageLauncherMarkerSuffix} {
		path := filepath.Join(folders["states"], name)
		if _, err := removeRecordFile(ctx, path, messageStateLimit, unchanged); err != nil {
			return false, err
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	if t.ID != "" && len(t.ID) <= 128 {
		path := filepath.Join(folders["ids"], messageDigest(t.ID)+".json")
		pointsHere := func(raw []byte) bool {
			var ref messageIDPointer
			return messageStoredJSON(raw, &ref) == nil && ref.ID == t.ID && ref.Key == key && ref.Token == t.Token
		}
		if _, err := removeRecordFile(ctx, path, 4096, func(raw []byte) bool { return pointsHere(raw) && unchanged(nil) }); err != nil {
			return false, err
		}
		raw, err := cas.ReadLimitContext(ctx, path, 4096)
		if err != nil && !errors.Is(err, fs.ErrNotExist) || raw != nil && pointsHere(raw) {
			return false, err
		}
	}
	return removeRecordFile(ctx, recordPath, messageRecordLimit, func(raw []byte) bool { return bytes.Equal(raw, observed) })
}

// collectStaleLocks removes the lock files in one record folder whose record
// is gone, when the lock file is older than grace and nobody holds it.
func collectStaleLocks(ctx context.Context, folder string, now time.Time, grace time.Duration) ([]recordRemoval, error) {
	entries, err := plainRecordEntries(folder)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, entry := range entries {
		present[entry.Name()] = true
	}
	var removed []recordRemoval
	var problems []error
	for _, entry := range entries {
		record, ok := strings.CutSuffix(entry.Name(), ".lock")
		if !ok || !strings.HasSuffix(record, ".json") || present[record] {
			continue
		}
		info, err := entry.Info()
		if err != nil || now.Sub(info.ModTime()) < grace {
			continue
		}
		gone, err := removeStaleLock(ctx, filepath.Join(folder, record))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
		if gone {
			removed = append(removed, recordRemoval{Kind: "lock", Key: record, Name: filepath.Join(filepath.Base(folder), entry.Name())})
		}
	}
	return removed, errors.Join(problems...)
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// collectLauncherMarkers removes launcher markers past the grace whose record
// is gone or holds another acceptance: a send stopped between its marker and
// its record.
func (s *messageStore) collectLauncherMarkers(ctx context.Context, folders map[string]string, now time.Time, grace time.Duration) ([]recordRemoval, error) {
	entries, err := os.ReadDir(folders["states"])
	if err != nil {
		return nil, err
	}
	var removed []recordRemoval
	var problems []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(problems, err)...)
		}
		name, ok := strings.CutSuffix(entry.Name(), messageLauncherMarkerSuffix)
		key, token, cut := strings.Cut(name, "-")
		if !ok || !cut || key == "" || !messageTargetValid(key, token) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < grace {
			continue
		}
		record, err := s.readRecord(ctx, key)
		if err != nil {
			problems = append(problems, fmt.Errorf("messages retention: %s: %w", entry.Name(), err))
			continue
		}
		if record != nil && record.Token == token {
			continue
		}
		path := filepath.Join(folders["states"], entry.Name())
		gone, err := removeRecordFile(ctx, path, messageStateLimit, func([]byte) bool { return true })
		if err != nil {
			problems = append(problems, err)
		}
		if gone {
			removed = append(removed, recordRemoval{Kind: "launcher marker", Key: key, Name: filepath.Join("states", entry.Name())})
		}
	}
	return removed, errors.Join(problems...)
}
