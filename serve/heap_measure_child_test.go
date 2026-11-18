package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const stoppedWorldChild = "OA_TEST_STOPPED_WORLD_CHILD"

const stoppedWorldMark = "heap measured with the world stopped for each collection"

// measuredWithStoppedWorld runs the calling test again in a child process
// with GODEBUG=gcstoptheworld=1 and answers true in that child, where the
// test measures. A concurrent collection counts what the program allocates
// while it marks as live for that cycle, so a fast-allocating turn reads as
// far more live heap than it holds; a collection that stops the program
// counts only what is reachable. The parent answers false after the child
// has passed and has reported that the setting was on.
func measuredWithStoppedWorld(t *testing.T) bool {
	t.Helper()
	if os.Getenv(stoppedWorldChild) == "1" {
		if !strings.Contains(","+os.Getenv("GODEBUG")+",", ",gcstoptheworld=1,") {
			t.Fatalf("the measuring child runs without gcstoptheworld=1: GODEBUG=%q", os.Getenv("GODEBUG"))
		}
		t.Log(stoppedWorldMark)
		return true
	}
	godebug := "gcstoptheworld=1"
	if prior := os.Getenv("GODEBUG"); prior != "" {
		godebug = prior + "," + godebug
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), stoppedWorldChild+"=1", "GODEBUG="+godebug)
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		t.Log(line)
	}
	if err != nil {
		t.Fatalf("the measuring child failed: %v", err)
	}
	if !strings.Contains(string(out), stoppedWorldMark) {
		t.Fatal("the measuring child did not report gcstoptheworld=1")
	}
	return false
}
