package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// selectShard narrows the run to one shard of testdata/windows-shards.tsv
// when OA_TEST_SHARD is i/N (scripts/serve_shards.py places the tests by
// measured time). The selection goes through the test.run flag, so the shard
// list needs no command line.
func selectShard() {
	spec := os.Getenv("OA_TEST_SHARD")
	if spec == "" {
		return
	}
	// A test that starts a child of this binary names the one test the child
	// runs with -run, and the child inherits OA_TEST_SHARD, often in another
	// folder. The named test stays, nothing of the shard is read and nothing
	// is written: a shard in its place, or a missing table, would leave the
	// parent waiting for a child that never runs it, and parents compare their
	// child's output exactly. The public build's shard job passes no -run.
	flag.Parse()
	if flag.Lookup("test.run").Value.String() != "" {
		return
	}
	var shard, count int
	if _, err := fmt.Sscanf(spec, "%d/%d", &shard, &count); err != nil || shard < 1 || shard > count {
		fmt.Fprintln(os.Stderr, "OA_TEST_SHARD wants i/N:", spec)
		os.Exit(2)
	}
	f, err := os.Open("testdata/windows-shards.tsv")
	if err != nil {
		fmt.Fprintln(os.Stderr, "shard table:", err)
		os.Exit(2)
	}
	defer f.Close()
	var names []string
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		fields := strings.Split(lines.Text(), "\t")
		if len(fields) == 3 && !strings.HasPrefix(fields[0], "#") && fields[2] == fmt.Sprint(shard) {
			names = append(names, regexp.QuoteMeta(fields[0]))
		}
	}
	if err := lines.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "shard table:", err)
		os.Exit(2)
	}
	selected := "^(" + strings.Join(names, "|") + ")$"
	if err := flag.Set("test.run", selected); err != nil {
		fmt.Fprintln(os.Stderr, "shard selection:", err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "serve shard %d/%d: %d tests\n", shard, count, len(names))
}

// shardChildVariable marks the child TestAChildOfAShardRunsTheTestItNames
// starts.
const shardChildVariable = "OA_TEST_SHARD_CHILD"

// TestAChildOfAShardRunsTheTestItNames starts a child of this test binary
// the way the fixtures do: OA_TEST_SHARD in its environment and -run naming
// one test, in the package folder and in a folder without the shard table.
// The child's first test must be that one, and its standard error stays
// empty; the test stops the child at the first other test it starts.
func TestAChildOfAShardRunsTheTestItNames(t *testing.T) {
	if os.Getenv(shardChildVariable) != "" {
		return
	}
	for _, place := range []struct{ name, dir string }{{"package folder", ""}, {"empty folder", t.TempDir()}} {
		t.Run(place.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.count=1", "-test.run=^TestAChildOfAShardRunsTheTestItNames$")
			cmd.Dir = place.dir
			cmd.Env = append(os.Environ(), "OA_TEST_SHARD=1/3", shardChildVariable+"=1")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ran := ""
			lines := bufio.NewScanner(out)
			for lines.Scan() {
				if name, ok := strings.CutPrefix(lines.Text(), "=== RUN   "); ok {
					ran = name
					break
				}
			}
			if ran != "TestAChildOfAShardRunsTheTestItNames" {
				cmd.Process.Kill()
				cmd.Wait()
				t.Fatalf("the child of shard 1/3 started %q, not the test its -run names; its standard error: %s", ran, stderr.String())
			}
			for lines.Scan() {
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("the child: %v; its standard error: %s", err, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("the child wrote to its standard error, which its parent may compare exactly: %q", stderr.String())
			}
		})
	}
}
