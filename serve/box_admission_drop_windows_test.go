//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// TestRuntimeDropsRemovedBoxesAndReportsTheCap: the runtime admits a box
// whose folder appears under its box root and drops it when the folder goes
// (KIT-B7). With its endpoints admitting as many containers as they hold, it
// writes one log line naming the cap and a box's start learns that too many
// boxes exist. Only folders are made: no profile, no box session.
func TestRuntimeDropsRemovedBoxesAndReportsTheCap(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, "boxes")
	endpoint := fmt.Sprintf(`\\.\pipe\oa-box-drop-%d`, os.Getpid())
	admission, err := listen.OpenAdmission([]string{endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Close()
	var mu sync.Mutex
	var lines []string
	saved := boxAdmissionLog
	boxAdmissionLog = func(v ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintln(v...))
	}
	t.Cleanup(func() { boxAdmissionLog = saved })
	release := admitRuntimeBoxes(runtimeFlags{stateDir: state}, admission)
	defer release()
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("never: %s", what)
			}
		}
	}
	admits := func(sid string) bool {
		for _, s := range admission.Containers() {
			if s == sid {
				return true
			}
		}
		return false
	}
	locate := func(name string) box.Box {
		ws := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		b, err := box.Locate(root, "drop-test", ws)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first := locate("first")
	sid := func(b box.Box) string {
		known, err := box.Boxes(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range known {
			if k.Subject == b.Subject {
				return k.SID
			}
		}
		t.Fatalf("%s is not listed", b.Subject)
		return ""
	}
	if err := os.MkdirAll(first.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	firstSID := sid(first)
	until("the new box admitted", func() bool { return admits(firstSID) })
	if ok, err := box.WaitForAdmission(t.Context(), root, firstSID, nil); !ok || err != nil {
		t.Fatalf("a box's start did not see its admission: %v %v", ok, err)
	}
	if err := os.RemoveAll(first.Dir); err != nil {
		t.Fatal(err)
	}
	until("the removed box dropped", func() bool { return !admits(firstSID) })

	// Fill the endpoints to their cap with containers that are no box.
	for i := 0; len(admission.Containers()) < 1024; i++ {
		if err := admission.Admit(fmt.Sprintf("S-1-15-2-7-7-7-7-7-7-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	second := locate("second")
	if err := os.MkdirAll(second.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	secondSID := sid(second)
	if ok, err := box.WaitForAdmission(t.Context(), root, secondSID, nil); ok || !errors.Is(err, box.ErrTooManyBoxes) {
		raw, _ := os.ReadFile(filepath.Join(root, "admission.json"))
		mu.Lock()
		t.Fatalf("a box past the cap: %v %v\nrecord %s\nlog %q", ok, err, raw, lines)
	}
	mu.Lock()
	logged := strings.Join(lines, "")
	mu.Unlock()
	if strings.Count(logged, "at most 1024 boxes") != 1 || !strings.Contains(logged, second.Subject) {
		t.Fatalf("the cap's log line: %q", logged)
	}
	if admits(secondSID) {
		t.Fatal("a box past the cap was admitted")
	}
}
