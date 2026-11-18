//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// TestBoxWhoseAdmissionCannotBeWithdrawnIsStopped: the server queries of a
// new box cannot be admitted, and withdrawing the box's endpoint admission
// fails too. The runtime logs both and stops the box (ruling 49.2). Only a
// folder is made: no profile, no box session.
func TestBoxWhoseAdmissionCannotBeWithdrawnIsStopped(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, "boxes")
	endpoint := fmt.Sprintf(`\\.\pipe\oa-box-stop-%d`, os.Getpid())
	admission, err := listen.OpenAdmission([]string{endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Close()
	var mu sync.Mutex
	var lines []string
	stopped := make(chan box.Entry, 1)
	savedLog, savedAdmit, savedRevoke, savedStop := boxAdmissionLog, admitServerQueries, revokeBox, stopBox
	t.Cleanup(func() { boxAdmissionLog, admitServerQueries, revokeBox, stopBox = savedLog, savedAdmit, savedRevoke, savedStop })
	boxAdmissionLog = func(v ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintln(v...))
	}
	admitServerQueries = func(...string) (func() error, error) { return nil, errors.New("server queries refused") }
	revokeBox = func(*listen.Admission, string) error { return errors.New("pipe readmit refused") }
	stopBox = func(stopRoot string, e box.Entry) error {
		if stopRoot != root {
			t.Errorf("stopped under %s", stopRoot)
		}
		select {
		case stopped <- e:
		default:
		}
		return nil
	}
	release := admitRuntimeBoxes(runtimeFlags{stateDir: state}, admission)
	defer release()

	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := box.Locate(root, "stop-test", ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wait := 30 * time.Second
	if deadline, ok := t.Deadline(); ok {
		wait = time.Until(deadline) / 2
	}
	select {
	case e := <-stopped:
		if e.Subject != b.Subject {
			t.Fatalf("stopped %s, not %s", e.Subject, b.Subject)
		}
	case <-time.After(wait):
		t.Fatal("the box was not stopped")
	}
	mu.Lock()
	logged := strings.Join(lines, "")
	mu.Unlock()
	if !strings.Contains(logged, "server queries refused") || !strings.Contains(logged, "pipe readmit refused") {
		t.Fatalf("the log: %q", logged)
	}
}

// TestABoxTheRuntimeCannotAdmitEndsItsStartsWait: the server queries of a
// new box cannot be admitted and its endpoint admission is withdrawn. The
// runtime records the box as failed, and a box's start returns at once with
// ErrAdmissionFailed instead of waiting.
func TestABoxTheRuntimeCannotAdmitEndsItsStartsWait(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, "boxes")
	endpoint := fmt.Sprintf(`\.\pipe\oa-box-failed-%d`, os.Getpid())
	admission, err := listen.OpenAdmission([]string{endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Close()
	savedLog, savedAdmit := boxAdmissionLog, admitServerQueries
	t.Cleanup(func() { boxAdmissionLog, admitServerQueries = savedLog, savedAdmit })
	boxAdmissionLog = func(v ...any) { t.Log(v...) }
	admitServerQueries = func(...string) (func() error, error) { return nil, errors.New("server queries refused") }
	release := admitRuntimeBoxes(runtimeFlags{stateDir: state}, admission)
	defer release()
	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := box.Locate(root, "failed-test", ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	known, err := box.Boxes(root)
	if err != nil || len(known) != 1 {
		t.Fatalf("the box is not listed: %v %v", known, err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), testWaitDeadline(t))
	defer cancel()
	if ok, err := box.WaitForAdmission(ctx, root, known[0].SID, nil); ok || !errors.Is(err, box.ErrAdmissionFailed) {
		t.Fatalf("the start of a box the runtime could not admit: %v %v", ok, err)
	}
	if slices.Contains(admission.Containers(), known[0].SID) {
		t.Fatal("the endpoints still admit the box")
	}
}
