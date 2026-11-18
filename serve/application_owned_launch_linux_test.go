//go:build linux

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

const ownedLinuxRole = "OA_SERVE_OWNED_LINUX_ROLE"

// TestLinuxOwnedHelper is the started program, by role. It does nothing in a
// test run of its own.
func TestLinuxOwnedHelper(t *testing.T) {
	switch os.Getenv(ownedLinuxRole) {
	case "helper":
		// Starts a grandchild in its own group, notes its id, and ends when
		// its standard input closes.
		sleep := exec.Command("sleep", "300")
		if err := sleep.Start(); err != nil {
			os.Exit(3)
		}
		if note := os.Getenv("OA_SERVE_OWNED_NOTE"); note != "" {
			//unchecked: the test reads the note's absence as a failed start
			_ = os.WriteFile(note, []byte(strconv.Itoa(sleep.Process.Pid)), 0o600)
		}
		//unchecked: the helper ends with its input
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case "runtime":
		// Starts the helper as the runtime does, prints the helper's and
		// its grandchild's ids, and waits to be killed.
		s, note, err := startOwnedLinuxHelper(context.Background(), os.Getenv("OA_SERVE_OWNED_PROGRAM"), os.Getenv("OA_SERVE_OWNED_NOTE"))
		if err != nil {
			fmt.Println("error", err)
			os.Exit(4)
		}
		grandchild := waitNote(context.Background(), note)
		fmt.Println(s.bindingValue().pid, grandchild)
		select {}
	}
}

// ownedLinuxBinding is a binding of this account's one Linux place.
func ownedLinuxBinding() (ownedApplicationBinding, error) {
	self, err := identity.Self()
	if err != nil {
		return ownedApplicationBinding{}, err
	}
	account, err := self.Account()
	if err != nil {
		return ownedApplicationBinding{}, err
	}
	return ownedApplicationBinding{application: "fixture", account: account, desktop: linuxAccountSession, runtimeEpoch: "e", manifestRevision: "r", imageCode: "k"}, nil
}

// copyHelper copies the test binary to dir/helper with mode.
func copyHelper(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "helper")
	// A test binary built on Windows reads its fixtures by a relative
	// C:/ path; the helper starts in its own folder, which gets the same
	// entry as this test's folder.
	if target, err := os.Readlink("C:"); err == nil {
		if err := os.Symlink(target, filepath.Join(dir, "C:")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// holdPinned holds program as the registration does and marks it pinned.
func holdPinned(ctx context.Context, program string) (ownedApplicationImage, error) {
	held, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return ownedApplicationImage{}, err
	}
	held.Pinned = true
	image := held.ownedImage()
	image.env = helperEnviron(os.Getenv("OA_SERVE_OWNED_NOTE"))
	return image, nil
}

// helperEnviron is this process's environment with the helper's role and
// note in place of its own: a child reads the first of a repeated name.
func helperEnviron(note string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, ownedLinuxRole+"=") && !strings.HasPrefix(kv, "OA_SERVE_OWNED_") {
			env = append(env, kv)
		}
	}
	return append(env, ownedLinuxRole+"=helper", "OA_SERVE_OWNED_NOTE="+note)
}

func startOwnedLinuxHelper(ctx context.Context, program, note string) (*ownedApplicationSession, string, error) {
	image, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, "", err
	}
	image.Pinned = true
	owned := image.ownedImage()
	owned.env = helperEnviron(note)
	binding, err := ownedLinuxBinding()
	if err != nil {
		return nil, "", err
	}
	s, err := startOwnedApplication(ctx, owned, binding, []string{"-test.run=^TestLinuxOwnedHelper$"}, func(context.Context, ownedApplicationBinding) error { return nil })
	return s, note, err
}

// waitNote waits for the helper's note of its grandchild's id.
func waitNote(ctx context.Context, note string) int {
	for ctx.Err() == nil {
		if raw, err := os.ReadFile(note); err == nil && len(raw) > 0 {
			pid, _ := strconv.Atoi(string(raw))
			return pid
		}
		time.Sleep(time.Millisecond)
	}
	return 0
}

// gone reports a process that no longer runs: absent, or a zombie.
func goneProcess(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	end := strings.LastIndexByte(string(raw), ')')
	return end > 0 && len(raw) > end+2 && raw[end+2] == 'Z'
}

func awaitProcessGone(t *testing.T, pid int, what string) {
	t.Helper()
	for !goneProcess(pid) {
		if t.Context().Err() != nil {
			t.Fatalf("%s %d still runs", what, pid)
		}
		time.Sleep(time.Millisecond)
	}
}

func testContext(t *testing.T) context.Context {
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		t.Cleanup(cancel)
	}
	return ctx
}

// TestLinuxOwnedLaunchStartsPinnedHelperInHomeFolder: an unsigned helper in a
// folder of the person's home, pinned by its registration, starts bound to
// its file; closing the session ends the helper and its grandchild.
func TestLinuxOwnedLaunchStartsPinnedHelperInHomeFolder(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp(home, "oa-owned-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := testContext(t)
	program := copyHelper(t, dir, 0o700)
	note := filepath.Join(dir, "note")
	s, _, err := startOwnedLinuxHelper(ctx, program, note)
	if err != nil {
		t.Fatal(err)
	}
	b := s.bindingValue()
	if b.pid <= 0 || b.generation == 0 {
		t.Fatalf("binding %+v", b)
	}
	grandchild := waitNote(ctx, note)
	if grandchild <= 0 {
		t.Fatal("the helper never started its grandchild")
	}
	if err := s.Close(); err != nil {
		t.Logf("close: %v", err)
	}
	awaitProcessGone(t, b.pid, "helper")
	awaitProcessGone(t, grandchild, "grandchild")
}

// TestLinuxOwnedLaunchRefusesChangedImage: a held helper whose file changes
// after the check does not run.
func TestLinuxOwnedLaunchRefusesChangedImage(t *testing.T) {
	ctx := testContext(t)
	dir := t.TempDir()
	program := copyHelper(t, dir, 0o700)
	note := filepath.Join(dir, "note")
	t.Setenv("OA_SERVE_OWNED_NOTE", note)
	image, err := holdPinned(ctx, program)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(program, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	binding, err := ownedLinuxBinding()
	if err != nil {
		t.Fatal(err)
	}
	s, err := startOwnedApplication(ctx, image, binding, []string{"-test.run=^TestLinuxOwnedHelper$"}, func(context.Context, ownedApplicationBinding) error { return nil })
	if err == nil {
		_ = s.Close()
		t.Fatal("a changed helper started")
	}
	if !strings.Contains(err.Error(), "held file metadata changed") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(note); statErr == nil {
		t.Fatal("the changed helper ran")
	}
}

// TestLinuxOwnedLaunchEndsWithRuntime: a runtime killed by SIGKILL takes its
// helper and the helper's grandchild with it.
func TestLinuxOwnedLaunchEndsWithRuntime(t *testing.T) {
	dir := t.TempDir()
	program := copyHelper(t, dir, 0o700)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestLinuxOwnedHelper$")
	cmd.Env = append(os.Environ(), ownedLinuxRole+"=runtime", "OA_SERVE_OWNED_PROGRAM="+program, "OA_SERVE_OWNED_NOTE="+filepath.Join(dir, "note"))
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("runtime line: %v", err)
	}
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] == "error" {
		t.Fatalf("runtime printed %q", line)
	}
	helper, _ := strconv.Atoi(fields[0])
	grandchild, _ := strconv.Atoi(fields[1])
	if helper <= 0 || grandchild <= 0 {
		t.Fatalf("runtime printed %q", line)
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	//unchecked: the runtime was killed
	_ = cmd.Wait()
	awaitProcessGone(t, helper, "helper")
	awaitProcessGone(t, grandchild, "grandchild")
}

// TestLinuxOwnedLaunchRefusesWithoutConnectionBinding: on a kernel that
// cannot bind an accepted connection to its process, the helper could never
// announce. It is refused before it starts, and one log line names the cause.
func TestLinuxOwnedLaunchRefusesWithoutConnectionBinding(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp(home, "oa-owned-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	missing := fmt.Errorf("%w: SO_PEERPIDFD is unavailable on this kernel", identity.ErrNoBinding)
	connectionBindingSupported = func() error { return missing }
	t.Cleanup(func() { connectionBindingSupported = identity.ConnectionBindingSupported })
	var logs strings.Builder
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	note := filepath.Join(dir, "note")
	s, _, err := startOwnedLinuxHelper(testContext(t), copyHelper(t, dir, 0o700), note)
	if err == nil {
		_ = s.Close()
		t.Fatal("the helper started on a kernel that cannot bind its announcement")
	}
	if _, statErr := os.Stat(note); statErr == nil {
		t.Fatal("the helper ran")
	}
	if n := strings.Count(logs.String(), "SO_PEERPIDFD is unavailable"); n != 1 {
		t.Fatalf("%d lines name the cause, want one: %s", n, logs.String())
	}
}
