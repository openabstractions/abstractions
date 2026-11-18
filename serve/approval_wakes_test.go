package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An asking app that is refused and asks again under new IDs wakes the
// answering chat only as often as the reply limit allows; the person's "No
// limit" refuses nothing for room; the file stays bounded.
func TestApprovalWakesEndARefuseLoopAndHonourNoLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), applicationApprovalWakesFile)
	now := time.UnixMilli(1_800_000_000_000)
	program := filepath.Join(t.TempDir(), "claude.exe")
	row := func(asking, id string) approvalWakeRow {
		return approvalWakeRow{Account: "S-1-5-21-1", Program: program, Asking: asking, ID: id}
	}
	if !reserveApprovalWake(t.Context(), path, row("opencode\x00ask", "a-1"), messageStartNoLimit, 2, now) ||
		!reserveApprovalWake(t.Context(), path, row("opencode\x00ask", "a-1"), messageStartNoLimit, 2, now) {
		t.Fatal("one approval offered twice must be counted once")
	}
	if !reserveApprovalWake(t.Context(), path, row("opencode\x00ask", "a-2"), messageStartNoLimit, 2, now) {
		t.Fatal("the second approval of the chat was refused")
	}
	if reserveApprovalWake(t.Context(), path, row("opencode\x00ask", "a-3"), messageStartNoLimit, 2, now) {
		t.Fatal("a refuse loop under new IDs went on past the reply limit")
	}
	if !reserveApprovalWake(t.Context(), path, row("opencode\x00ask", "a-3"), messageStartNoLimit, 2, now.Add(time.Hour)) {
		t.Fatal("the next hour did not free the asking chat")
	}
	for i := range approvalWakesKept + 10 {
		if !reserveApprovalWake(t.Context(), path, row(fmt.Sprintf("opencode\x00chat-%d", i), fmt.Sprintf("n-%d", i)), messageStartNoLimit, 0, now.Add(2*time.Hour)) {
			t.Fatal("No limit refused a wake", i)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v approvalWakes
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Wakes) > approvalWakesKept {
		t.Fatal("the file is not bounded", len(v.Wakes), err)
	}
	limited := filepath.Join(t.TempDir(), applicationApprovalWakesFile)
	for i := range 10 {
		if !reserveApprovalWake(t.Context(), limited, row(fmt.Sprintf("opencode\x00c-%d", i), fmt.Sprintf("l-%d", i)), 10, 0, now) {
			t.Fatal("a wake within the hourly setting was refused", i)
		}
	}
	if reserveApprovalWake(t.Context(), limited, row("opencode\x00c-10", "l-10"), 10, 0, now) {
		t.Fatal("the hourly setting did not hold")
	}
}
