package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

// launcherFormerRoster is the roster a launcher keeps after its app's name
// moved, and the Keep identity whose receipts proved it.
type launcherFormerRoster struct{ program, keep string }

// noteLauncherKeep records the Keep identity the person gave the app at
// program in account, as the app's enrollment read last found it.
func (s *messageStore) noteLauncherKeep(account, program, keptIdentity string) {
	s.launcherKeep.Store(account+"\x00"+identity.NormalizeSubjectProgram(program), keptIdentity)
}

// launcherFormerOf is the roster program a launcher at program keeps, ""
// when it keeps its own. A roster proved by another Keep than the app's
// current one is not kept.
func (s *messageStore) launcherFormerOf(account, program string) string {
	key := account + "\x00" + identity.NormalizeSubjectProgram(program)
	v, ok := s.launcherFormer.Load(key)
	if !ok {
		return ""
	}
	former := v.(launcherFormerRoster)
	if keep, noted := s.launcherKeep.Load(key); noted && keep.(string) != former.keep {
		return ""
	}
	return former.program
}

// launcherProgram is the program whose roster a launcher at program keeps:
// the roster of the program its app's name moved from, when one was found
// for it, and its own otherwise.
func (s *messageStore) launcherProgram(account, program string) string {
	if former := s.launcherFormerOf(account, program); former != "" {
		return former
	}
	return program
}

// adoptFormerLauncherRoster finds the roster a launcher at to keeps: the
// account's roster whose program no registration names and whose chat
// receipts name the Keep identity the person gave the app at to. With
// several, the one seen last wins. With none, the launcher keeps its own. A
// roster or receipt that cannot be read is passed over and returned.
func (s *messageStore) adoptFormerLauncherRoster(ctx context.Context, account, to, keptIdentity string, registered func(string) bool) ([]string, error) {
	folder := filepath.Join(s.dir, "sequences")
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var skipped []string
	best, bestSeen := "", int64(0)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "launcher-") || strings.HasPrefix(name, "launcher-replacements-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(folder, name)
		raw, err := cas.ReadLimitContext(ctx, path, messageLauncherRosterLimit)
		var named struct{ Account, Program string }
		if err == nil && raw != nil {
			err = json.Unmarshal(raw, &named)
		}
		if err != nil {
			s.passOverCarryFile(&skipped, path, err)
			continue
		}
		if raw == nil || named.Account != account || named.Program == "" ||
			identity.SameSubjectProgram(named.Program, to) || registered(identity.NormalizeSubjectProgram(named.Program)) {
			continue
		}
		roster, err := s.readLauncherRoster(ctx, raw, account, named.Program)
		if err != nil {
			s.passOverCarryFile(&skipped, path, err)
			continue
		}
		s.carryFileRead(path)
		for inbox, chat := range roster.Chats {
			key := s.chatOccurrenceKey(account, named.Program, chat.VendorChat, inbox)
			receipt, err := s.readChatReceipt(ctx, key)
			if err != nil {
				s.passOverCarryFile(&skipped, s.chatEnrollmentPath(key), err)
				continue
			}
			if receipt.EnrollmentIdentity == keptIdentity && chat.Seen > bestSeen {
				best, bestSeen = named.Program, chat.Seen
			}
		}
	}
	key := account + "\x00" + identity.NormalizeSubjectProgram(to)
	if best == "" {
		s.launcherFormer.Delete(key)
		return skipped, nil
	}
	if previous, loaded := s.launcherFormer.Swap(key, launcherFormerRoster{program: best, keep: keptIdentity}); !loaded || previous.(launcherFormerRoster).program != best {
		log.Printf("messages: a launcher keeps the roster of the program its app moved from")
	}
	return skipped, nil
}
