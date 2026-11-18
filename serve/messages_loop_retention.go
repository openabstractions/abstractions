package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// A small, independent pass ages one hash shard at a time. Accepted message
// expiry still belongs to its existing writer and never takes the loop lock.
func (s *messageStore) sweepMessageLoops(ctx context.Context) {
	now := s.now().UnixMilli()
	next := s.loopSweepNext.Load()
	if now < next || !s.loopSweepNext.CompareAndSwap(next, now+time.Minute.Milliseconds()) {
		return
	}
	shard := fmt.Sprintf("%02x", byte(s.loopSweepShard.Add(1)-1))
	budget, cancel := messageLoopContext(ctx)
	defer cancel()
	_ = s.sweepMessageLoopShard(budget, shard)
}

func (s *messageStore) sweepMessageLoopShard(ctx context.Context, shard string) error {
	if !s.loopSweepMu.TryLock() {
		return nil
	}
	defer s.loopSweepMu.Unlock()
	if s.loopSweepCursor == nil {
		s.loopSweepCursor = map[string]int{}
	}
	conversationErr := s.sweepLoopDirectory(ctx, filepath.Join(s.loopDir(), "conversations", shard), func(key string) error {
		row, err := s.readLoopState(ctx, key)
		if err != nil || row == nil || row.ExpiresAt > s.now().UnixMilli() || len(row.Reports) != 0 {
			return err
		}
		return s.withMessageLoop(ctx, key, func() error {
			row, err := s.readLoopState(ctx, key)
			if err != nil || row == nil || len(row.Reports) != 0 {
				return err
			}
			if err = s.recoverMessageLoop(ctx, row); err != nil {
				return err
			}
			if row.ExpiresAt > s.now().UnixMilli() {
				return nil
			}
			return errors.Join(removeExpiredLoopFile(ctx, s.loopPath(key)), removeExpiredLoopFile(ctx, s.loopStopPath(key)))
		})
	})
	chats := filepath.Join(s.loopDir(), "chats", shard)
	epochErr := s.sweepLoopDirectory(ctx, chats, func(key string) error {
		path := filepath.Join(chats, key+".json")
		raw, err := cas.ReadLimitContext(ctx, path, 128)
		if err != nil || raw == nil {
			return err
		}
		epoch, err := readMessageLoopEpoch(raw)
		if err != nil || epoch.ExpiresAt > s.now().UnixMilli() {
			return err
		}
		removed := false
		err = cas.ChangeLimitContext(ctx, path, 128, func(current []byte) ([]byte, error) {
			if current == nil {
				return nil, nil
			}
			epoch, err := readMessageLoopEpoch(current)
			if err != nil || epoch.ExpiresAt > s.now().UnixMilli() {
				return current, err
			}
			// The CAS callback holds the epoch owner through deletion.
			err = os.Remove(path)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
			removed = err == nil
			return current, err
		})
		if err == nil && removed {
			_, err = removeStaleLock(ctx, path)
		}
		return err
	})
	return errors.Join(conversationErr, epochErr)
}

func removeExpiredLoopFile(ctx context.Context, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := removeStaleLock(ctx, path)
	return err
}

func (s *messageStore) sweepLoopDirectory(ctx context.Context, directory string, visit func(string) error) error {
	open := func() (*os.File, error) {
		d, err := os.Open(directory)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return d, err
	}
	d, err := open()
	if err != nil || d == nil {
		return err
	}
	defer func() {
		if d != nil {
			d.Close()
		}
	}()
	cursor := s.loopSweepCursor[directory]
	for skipped := 0; skipped < cursor; {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := d.ReadDir(min(64, cursor-skipped))
		skipped += len(batch)
		if errors.Is(err, io.EOF) {
			d.Close()
			d, err = open()
			if err != nil || d == nil {
				return err
			}
			cursor = 0
			break
		}
		if err != nil {
			return err
		}
	}
	entries, readErr := d.ReadDir(64)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	shard := filepath.Base(directory)
	var first error
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return err
		}
		cursor++
		s.loopSweepCursor[directory] = cursor
		base := entry.Name()
		if entry.IsDir() {
			continue
		}
		if old, ok := strings.CutSuffix(base, ".lock"); ok {
			key, ok := strings.CutSuffix(old, ".json")
			if !ok || !oasetup.AgentHex(key, 32) || key[:2] != shard {
				continue
			}
			// Only the Go CAS writer owns this shard. An active, named
			// record preserves its lock and a live handle cannot be removed.
			if _, err := removeStaleLock(ctx, filepath.Join(directory, old)); err != nil && first == nil {
				first = err
			}
			continue
		}
		key, ok := strings.CutSuffix(base, ".json")
		if !ok || !oasetup.AgentHex(key, 32) || key[:2] != shard {
			continue
		}
		if err := visit(key); err != nil && first == nil {
			first = err
		}
	}
	if len(entries) < 64 {
		s.loopSweepCursor[directory] = 0
	}
	return first
}
