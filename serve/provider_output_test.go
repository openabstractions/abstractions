package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// A provider line past the limit is cut there and its rest dropped up to the
// next newline; the reader goes on with the next line and never stops on a
// line longer than any buffer (security review of L3, findings 4 and 5).
func TestProviderOutputCutsALongLineAndReadsOn(t *testing.T) {
	var mu sync.Mutex
	var got []string
	launch := &providerLaunch{name: "long", program: "p", id: "x"}
	output, err := openProviderOutput(launch, func(_ *providerLaunch, stream, line string) {
		mu.Lock()
		got = append(got, stream+":"+line)
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("a", 2<<20) + "TOKENREST"
	if _, err := output.stderr.WriteString("first\n" + long + "\nlast\n"); err != nil {
		t.Fatal(err)
	}
	output.started()
	if tail := output.tail(); tail != "last" {
		t.Fatalf("tail %q", tail)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != "stderr:first" || got[2] != "stderr:last" || len(got[1]) != len("stderr:")+providerLineLimit || strings.Contains(got[1], "TOKENREST") {
		t.Fatalf("lines %d: first %q last %q", len(got), got[0], got[len(got)-1])
	}
}

// The earlier provider-logs folder is removed with its own files only; a
// link or junction in its place is never followed (security review of L3,
// finding 1).
func TestLegacyProviderLogsNeverFollowALink(t *testing.T) {
	state := t.TempDir()
	p := &runtimeProviders{dir: filepath.Join(state, providersDir)}
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "important.log"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(state, legacyProviderLogs)
	if err := os.Symlink(target, link); err != nil {
		// Windows without the symbolic link privilege: a junction.
		if runtime.GOOS != "windows" {
			t.Skipf("no symbolic link here: %v", err)
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("no junction here: %v %s", err, out)
		}
	}
	p.removeLegacyLogs()
	if _, err := os.Stat(filepath.Join(target, "important.log")); err != nil {
		t.Fatalf("a file behind the link went: %v", err)
	}
	if err := os.Remove(filepath.Join(state, legacyProviderLogs)); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(state, legacyProviderLogs)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"modelhost.log", "modelhost.log.1", "modelhost.crash"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(time.Now().String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	crash := providerCrashFolder(p.dir)
	if err := os.MkdirAll(crash, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crash, "modelhost.crash"), []byte("panic: planted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.removeLegacyLogs()
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("the earlier folder stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(crash, "modelhost.crash")); !os.IsNotExist(err) {
		t.Fatalf("a crash file named by path stayed: %v", err)
	}
}
