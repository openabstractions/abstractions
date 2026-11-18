package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplicationActivityDamagedLineKeepsRestAndLogs(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	dir := t.TempDir()
	path := filepath.Join(dir, "activity.json")
	buf.Reset()
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := &applicationActivityLog{path: path}
	write(`[{"at":1,"app":"good","what":"install","outcome":"applied"},{"at":"bad","app":"broken"}]`)
	lines := l.lines()
	if len(lines) != 1 || lines[0].App != "good" {
		t.Fatalf("good line lost beside a damaged one: %+v", lines)
	}
	if !strings.Contains(buf.String(), "damaged") || strings.Count(strings.TrimSpace(buf.String()), "\n") != 0 {
		t.Fatalf("log line: %q", buf.String())
	}
	buf.Reset()
	write(`[{"at":1,"app":"go`)
	if lines := l.lines(); len(lines) != 0 || !strings.Contains(buf.String(), "unreadable") {
		t.Fatalf("half-written file: %+v %q", lines, buf.String())
	}
}
