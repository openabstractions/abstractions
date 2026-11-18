package main

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestLauncherRefusalHistoryKeepsRecentDistinctProcessReasons(t *testing.T) {
	var log launcherRefusalLog
	birth := time.Unix(42, 0)
	first := launcherRefusalKey{pid: 12, birth: birth, reason: launcherUnread}
	otherReason := launcherRefusalKey{pid: 12, birth: birth, reason: launcherUnidentified}
	nextBirth := launcherRefusalKey{pid: 12, birth: birth.Add(time.Second), reason: launcherUnread}
	for _, step := range []struct {
		key    launcherRefusalKey
		detail bool
	}{
		{first, true},
		{first, false},
		{otherReason, true},
		{nextBirth, true},
		{otherReason, false},
		{first, true},
		{nextBirth, false},
	} {
		detail, suppressed := log.reserve(step.key, 0, 2, 8, time.Second)
		if detail != step.detail || suppressed != 0 {
			t.Errorf("key %+v: detail=%t, want %t; summary=%d", step.key, detail, step.detail, suppressed)
		}
		if len(log.seen) > 2 || len(log.keys) > 2 || len(log.seen) != len(log.keys) {
			t.Fatalf("history exceeds its two slots: set=%d, ring=%d", len(log.seen), len(log.keys))
		}
	}
}

func TestLauncherRefusalBudgetSharesCreditsAndKeepsMonotonicTime(t *testing.T) {
	var log launcherRefusalLog
	const step = time.Second
	birth := time.Unix(42, 0)
	for _, test := range []struct {
		name       string
		pid        int
		birth      time.Time
		elapsed    time.Duration
		detail     bool
		suppressed uint64
	}{
		{"initial detail", 1, birth, 0, true, 0},
		{"second initial detail", 2, birth, 0, true, 0},
		{"last initial credit records first suppression", 3, birth, 0, false, 1},
		{"duplicate suppression", 3, birth, 0, false, 0},
		{"wall rollback", 4, birth.Add(-time.Hour), 0, false, 0},
		{"wall jump", 5, birth.Add(time.Hour), 0, false, 0},
		{"notice waits", 3, birth, step, false, 0},
		{"refill admits detail", 6, birth, step, true, 0},
		{"stale elapsed sample", 7, birth, 0, false, 0},
		{"refill admits detail between notices", 8, birth, 2 * step, true, 0},
		{"second notice uses refill", 8, birth, 3 * step, false, 3},
		{"suppression after second notice", 9, birth, 3 * step, false, 0},
		{"large elapsed jump gives one burst", 10, birth, time.Hour, true, 1},
		{"large jump gives remaining credit", 11, birth, time.Hour, true, 0},
		{"rollback gives no surplus", 12, birth, step, false, 0},
		{"half interval gives no credit", 13, birth, time.Hour + step/2, false, 0},
		{"full interval refills", 14, birth, time.Hour + step, true, 0},
	} {
		key := launcherRefusalKey{pid: test.pid, birth: test.birth, reason: launcherUnread}
		detail, suppressed := log.reserve(key, test.elapsed, 16, 3, step)
		if detail != test.detail || suppressed != test.suppressed {
			t.Errorf("%s: got (%t, %d), want (%t, %d)", test.name, detail, suppressed, test.detail, test.suppressed)
		}
	}
}

func TestLauncherRefusalSuppressionCountSaturates(t *testing.T) {
	var log launcherRefusalLog
	key := launcherRefusalKey{pid: 1, reason: launcherUnread}
	log.reserve(key, 0, 4, 2, time.Second)
	key.pid++
	log.reserve(key, 0, 4, 2, time.Second)
	log.suppressed = math.MaxUint64 - 1
	for _, pid := range []int{3, 4} {
		key.pid = pid
		if detail, count := log.reserve(key, 0, 4, 2, time.Second); detail || count != 0 {
			t.Fatalf("exhausted budget emitted (%t, %d)", detail, count)
		}
	}
	if detail, count := log.reserve(key, 2*time.Second, 4, 2, time.Second); detail || count != math.MaxUint64 {
		t.Fatalf("saturated notice emitted (%t, %d)", detail, count)
	}
}

func TestLauncherRefusalBudgetSerializesConcurrentDuplicates(t *testing.T) {
	var log launcherRefusalLog
	var workers sync.WaitGroup
	pids := []int{1, 1, 2, 1, 3, 4, 4}
	type reservation struct {
		detail bool
		count  uint64
	}
	writes := make(chan reservation, len(pids))
	for _, pid := range pids {
		workers.Go(func() {
			key := launcherRefusalKey{pid: pid, reason: launcherUnread}
			detail, count := log.reserve(key, 0, 4, 3, time.Second)
			writes <- reservation{detail, count}
		})
	}
	workers.Wait()
	close(writes)
	details, firstNotices := 0, 0
	for wrote := range writes {
		if wrote.detail {
			details++
		}
		if wrote.count != 0 {
			firstNotices++
			if wrote.count != 1 {
				t.Errorf("first notice count=%d, want 1", wrote.count)
			}
		}
	}
	if details != 2 || firstNotices != 1 || len(log.seen) != 4 {
		t.Fatalf("concurrent detail writes=%d, first notices=%d, seen keys=%d", details, firstNotices, len(log.seen))
	}
	key := launcherRefusalKey{pid: 1, reason: launcherUnread}
	if detail, count := log.reserve(key, 3*time.Second, 4, 3, time.Second); detail || count != 1 {
		t.Fatalf("next notice emitted (%t, %d), want (false, 1)", detail, count)
	}
}
