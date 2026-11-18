package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

// boxRemovals carries the runtime's box removals to the state it keeps per
// box. The box admission publishes a box's subject once it sees the box's
// folder gone (KIT-B7); the message store then retires the chats that box
// retained, so no removed box's chat stays listed.
var boxRemovals boxRemovalHub

type boxRemovalHub struct {
	mu        sync.Mutex
	followers map[*func(string)]struct{}
}

// follow calls removed with each box subject published until ctx ends.
// removed runs on the publisher's goroutine and must not block.
func (h *boxRemovalHub) follow(ctx context.Context, removed func(string)) {
	h.mu.Lock()
	if h.followers == nil {
		h.followers = map[*func(string)]struct{}{}
	}
	key := &removed
	h.followers[key] = struct{}{}
	h.mu.Unlock()
	context.AfterFunc(ctx, func() {
		h.mu.Lock()
		delete(h.followers, key)
		h.mu.Unlock()
	})
}

func (h *boxRemovalHub) publish(subject string) {
	if !identity.ValidOneBoxSubject(subject) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for removed := range h.followers {
		(*removed)(subject)
	}
}

// followBoxRemovals retires each removed box's retained chats in s until ctx
// ends. A retirement that fails writes a log line; the chats stay listed.
func followBoxRemovals(ctx context.Context, s *messageStore) {
	boxRemovals.follow(ctx, func(box string) {
		go func() {
			if err := s.retireBox(ctx, box); err != nil && ctx.Err() == nil {
				log.Printf("messages: retiring the chats of removed %s: %v", box, err)
			}
		}()
	})
}

// retireBox retires every chat box retained in each launcher roster, and
// settles their queues: a message waiting for one is undelivered with
// receiver_gone. Each roster is retired on its own.
func (s *messageStore) retireBox(ctx context.Context, box string) error {
	if !identity.ValidOneBoxSubject(box) {
		return errMessageRosterConflict
	}
	dir := filepath.Join(s.dir, "sequences")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	retired := false
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "launcher-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := cas.ReadLimitContext(ctx, filepath.Join(dir, name), messageLauncherRosterLimit)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var head struct{ Account, Program string }
		if json.Unmarshal(raw, &head) != nil || head.Account == "" || head.Program == "" ||
			s.launcherRosterPath(head.Account, head.Program) != filepath.Join(dir, name) {
			continue
		}
		roster, err := s.launcherRoster(ctx, head.Account, head.Program)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !roster.holdsBox(box) {
			continue
		}
		if _, _, err := s.reconcileLauncherRoster(ctx, head.Account, head.Program, box, nil, true); err != nil {
			errs = append(errs, err)
			continue
		}
		retired = true
		errs = append(errs, s.settleLauncherRetirements(ctx, head.Account, head.Program, box))
	}
	if retired {
		s.advance()
	}
	return errors.Join(errs...)
}

// holdsBox reports a chat box retains, or a retired one whose queue is
// still settling.
func (r messageLauncherRoster) holdsBox(box string) bool {
	for _, chat := range r.Chats {
		if chat.Box == box {
			return true
		}
	}
	for _, chat := range r.Retired {
		if chat.Box == box && chat.Pending {
			return true
		}
	}
	return false
}
