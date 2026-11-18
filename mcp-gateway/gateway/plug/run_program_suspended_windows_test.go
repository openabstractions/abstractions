package plug

import (
	"context"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The program starts suspended: when its image is compared with the held
// file, none of its code has run. It goes on once the image matches.
func TestTheProgramRunsOnlyAfterItsImageIsCompared(t *testing.T) {
	program := copyOfThisTest(t)
	saved := checkStartedFromHeld
	t.Cleanup(func() { checkStartedFromHeld = saved })
	var suspended bool
	checkStartedFromHeld = func(ctx context.Context, p *os.Process, held *os.File) error {
		suspended = firstThreadSuspended(t, p.Pid)
		return saved(ctx, p, held)
	}
	cmd, err := startHeld(t.Context(), Command{Program: program, Args: []string{"-test.run=^$"}}, "", true, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the program did not go on after the comparison: %v", err)
	}
	if !suspended {
		t.Fatal("the program ran before its image was compared")
	}
}

var procSuspendThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("SuspendThread")

// firstThreadSuspended reports whether a thread of pid is suspended. It
// suspends the thread once to read its count and resumes it at once.
func firstThreadSuspended(t *testing.T, pid int) bool {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(pid) {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(thread)
		r, _, callErr := procSuspendThread.Call(uintptr(thread))
		if int32(r) == -1 {
			t.Fatal(callErr)
		}
		before := uint32(r)
		if _, err := windows.ResumeThread(thread); err != nil {
			t.Fatal(err)
		}
		return before > 0
	}
	t.Fatal("the started program has no thread")
	return false
}
