//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// idleActivity is one process's cumulative CPU time, I/O operation counts
// and thread context switches, read from the kernel's process table.
type idleActivity struct {
	CPU                  time.Duration
	Reads, Writes, Other int64
	Switches             uint64
	// threads are each thread's context switches by thread id.
	threads map[uintptr]uint32
}

// minus is the activity since b. A thread's switches count from b's reading
// of it, or from its start when it began after b; a thread that ended
// since b counts nothing.
func (a idleActivity) minus(b idleActivity) idleActivity {
	d := idleActivity{CPU: a.CPU - b.CPU, Reads: a.Reads - b.Reads, Writes: a.Writes - b.Writes, Other: a.Other - b.Other}
	for id, n := range a.threads {
		d.Switches += uint64(n - b.threads[id])
	}
	return d
}

func (a idleActivity) String() string {
	return fmt.Sprintf("cpu %v, reads %d, writes %d, other %d, context switches %d", a.CPU, a.Reads, a.Writes, a.Other, a.Switches)
}

// idleThreadInformation is SYSTEM_THREAD_INFORMATION on 64-bit Windows.
type idleThreadInformation struct {
	KernelTime, UserTime, CreateTime int64
	WaitTime                         uint32
	StartAddress                     uintptr
	ClientID                         [2]uintptr
	Priority, BasePriority           int32
	ContextSwitches                  uint32
	ThreadState, WaitReason          uint32
}

// processIdleActivity reads pid's activity from one snapshot of the
// kernel's process table.
func processIdleActivity(t *testing.T, pid int) idleActivity {
	t.Helper()
	size := uint32(1 << 20)
	var buf []byte
	for {
		buf = make([]byte, size)
		var need uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), size, &need)
		if err == nil {
			break
		}
		if err != windows.STATUS_INFO_LENGTH_MISMATCH {
			t.Fatalf("NtQuerySystemInformation: %v", err)
		}
		size = max(need, size) * 2
	}
	for off := 0; ; {
		p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buf[off]))
		if int(p.UniqueProcessID) == pid {
			a := idleActivity{CPU: time.Duration(p.UserTime+p.KernelTime) * 100,
				Reads: p.ReadOperationCount, Writes: p.WriteOperationCount, Other: p.OtherOperationCount, threads: map[uintptr]uint32{}}
			threads := unsafe.Pointer(uintptr(unsafe.Pointer(p)) + unsafe.Sizeof(*p))
			for i := uint32(0); i < p.NumberOfThreads; i++ {
				th := (*idleThreadInformation)(unsafe.Add(threads, uintptr(i)*unsafe.Sizeof(idleThreadInformation{})))
				a.threads[th.ClientID[1]] = th.ContextSwitches
			}
			return a
		}
		if p.NextEntryOffset == 0 {
			t.Fatalf("process %d is not running", pid)
		}
		off += int(p.NextEntryOffset)
	}
}

// idleSettle outlasts the runtime's start and the one-time passes after it:
// the log store's first sync and the standing clock's first pass, each 30
// seconds after the start.
const idleSettle = 35 * time.Second

// TestIdleRuntimeHasNoWakesOrReads starts the runtime as its own process,
// as a person's machine runs it, lets its start settle, and reads its CPU,
// I/O and thread context switches from outside over an idle window. An idle
// runtime does no I/O, stays under 1% of a core and wakes no more than the
// Go runtime's own housekeeping, at most once a second. The window is a
// share of the test's own deadline. With OA_IDLE_TRACE_OUT set, the runtime
// writes an execution trace there that names any goroutine that woke.
func TestIdleRuntimeHasNoWakesOrReads(t *testing.T) {
	_, args := isolatedRuntime(t)
	c := exec.Command(os.Args[0], "-test.run=^TestSupervisedProcessHelper$")
	c.Env = helperEnv("runtime", args)
	if out := os.Getenv("OA_IDLE_TRACE_OUT"); out != "" {
		c.Env = append(c.Env, "OA_IDLE_TRACE="+out)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	c.Stdin = r
	lines := processLines(t, c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Process.Kill()
	r.Close()
	expectLine(t, lines, "READY 1")
	window := min(time.Until(testWaitDeadline(t))/4, 20*time.Second)
	pid := c.Process.Pid
	settle := time.NewTimer(idleSettle)
	<-settle.C
	before := processIdleActivity(t, pid)
	quiet := time.NewTimer(window)
	<-quiet.C
	idle := processIdleActivity(t, pid).minus(before)
	w.Close()
	expectLine(t, lines, "EXIT")
	c.Wait()
	t.Logf("idle %v runtime (pid %d): %v", window, pid, idle)
	if idle.Reads != 0 {
		t.Errorf("%d reads while idle", idle.Reads)
	}
	if idle.Writes != 0 || idle.Other != 0 {
		t.Errorf("%d writes and %d other I/O while idle", idle.Writes, idle.Other)
	}
	if bound := uint64(window / time.Second); idle.Switches > bound {
		t.Errorf("%d wakes while idle, above the Go runtime's own %d", idle.Switches, bound)
	}
	if idle.CPU*100 >= window {
		t.Errorf("idle CPU %v over %v is 1%% of a core or more", idle.CPU, window)
	}
}
