//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"golang.org/x/sys/windows"
)

var (
	consoleTestKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	procWriteConsoleInputTest = consoleTestKernel32.NewProc("WriteConsoleInputW")
	procGetConsoleProcessList = consoleTestKernel32.NewProc("GetConsoleProcessList")
	consoleTestUserenv        = windows.NewLazySystemDLL("userenv.dll")
	procCreateProfileTest     = consoleTestUserenv.NewProc("CreateAppContainerProfile")
	procDeleteProfileTest     = consoleTestUserenv.NewProc("DeleteAppContainerProfile")
	procDeriveProfileSIDTest  = consoleTestUserenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	consoleTestRoleVariable   = "OA_SERVE_CONSOLE_TEST_ROLE"
	consoleTestSIDVariable    = "OA_SERVE_CONSOLE_TEST_SID"
	consoleTestGuestVariable  = "OA_SERVE_CONSOLE_TEST_GUEST"
	consoleTestInjectedText   = "rem oa-console-test"
	consoleTestRunArgument    = "-test.run=^TestSandboxedGuestConsoleInputIsDiscarded$"
)

// consoleKeyRecord is a Windows INPUT_RECORD holding a KEY_EVENT_RECORD.
type consoleKeyRecord struct {
	EventType uint16
	_         uint16
	KeyDown   int32
	Repeat    uint16
	Key       uint16
	Scan      uint16
	Char      uint16
	Control   uint32
}

// TestSandboxedGuestConsoleInputIsDiscarded: a program in an AppContainer
// that shares the console cannot write keystrokes into its input. It can make
// the console queue input (a query's reply) and change the input mode. Once
// it ends, the session's release leaves no input for the shell that reads
// next, and the input and output modes are the ones recorded before the
// program started (KIT-B5). The host runs in a new console without a window, never the
// caller's.
func TestSandboxedGuestConsoleInputIsDiscarded(t *testing.T) {
	if os.Getenv(consoleTestRoleVariable) == "host" {
		consoleTestHost()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(bin, "console-test.exe")
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := consoleTestContainer(t)
	consoleTestGrantRead(t, bin, sid)
	host := exec.Command(program, consoleTestRunArgument)
	host.Dir = bin
	host.Env = append(consoleTestEnvironment(), consoleTestRoleVariable+"=host", consoleTestSIDVariable+"="+sid.String(), consoleTestGuestVariable+"="+program)
	// A console of its own without a window: the guest's keystrokes reach
	// only this console.
	host.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := host.CombinedOutput()
	report := string(out)
	if err != nil {
		t.Fatalf("host: %v\n%s", err, report)
	}
	var before, after int
	var modeKept, outModeKept bool
	found := false
	for _, line := range strings.Split(report, "\n") {
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "pending-before=%d pending-after=%d mode-kept=%t out-mode-kept=%t", &before, &after, &modeKept, &outModeKept); err == nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("the host reported no counts:\n%s", report)
	}
	// Windows refuses WriteConsoleInput to an AppContainer; the shell would
	// run keystrokes the box wrote.
	if !strings.Contains(report, "guest-write-input=refused") {
		t.Fatalf("the console accepted keystrokes from the sandboxed guest:\n%s", report)
	}
	if before == 0 {
		t.Fatalf("the console queued no reply to the sandboxed guest's query before release:\n%s", report)
	}
	if after != 0 {
		t.Fatalf("%d console input events remain for the shell after release:\n%s", after, report)
	}
	if !modeKept {
		t.Fatalf("the console input mode was not restored:\n%s", report)
	}
	if !outModeKept {
		t.Fatalf("the console output mode was not restored:\n%s", report)
	}
}

// consoleTestHost runs in its own console: it starts the guest in the
// container through startConsoleGuest, waits for it, and prints the console
// input pending before and after release.
func consoleTestHost() {
	fail := func(format string, args ...any) {
		fmt.Printf("host: "+format+"\n", args...)
		os.Exit(2)
	}
	var ids [8]uint32
	if n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids))); n != 1 {
		fail("the console is shared with %d processes; refusing to queue input in it", n)
	}
	conin, err := consoleTestOpenInput()
	if err != nil {
		fail("CONIN$: %v", err)
	}
	defer windows.CloseHandle(conin)
	var mode uint32
	if err := windows.GetConsoleMode(conin, &mode); err != nil {
		fail("console mode: %v", err)
	}
	conout, err := consoleTestOpen("CONOUT$")
	if err != nil {
		fail("CONOUT$: %v", err)
	}
	defer windows.CloseHandle(conout)
	var outMode uint32
	if err := windows.GetConsoleMode(conout, &outMode); err != nil {
		fail("console output mode: %v", err)
	}
	if n :=consoleTestPending(conin); n != 0 {
		fail("a new console holds %d input events", n)
	}
	stdin := os.NewFile(uintptr(conin), "CONIN$")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	guest := os.Getenv(consoleTestGuestVariable)
	process, release, err := startConsoleGuest(ctx, supervision.Options{Executable: guest, Args: []string{"serve", "runtime", "--supervised", "console-guest", "-"}, Dir: filepath.Dir(guest),
		Env: consoleTestEnvironment(), Stdin: stdin, Stdout: os.Stdout, Stderr: os.Stdout,
		Container: os.Getenv(consoleTestSIDVariable), ForceTimeout: 5 * time.Second})
	if err != nil {
		fail("start: %v", err)
	}
	if code, err := process.Wait(); err != nil || code != 0 {
		fail("guest exit %d: %v", code, err)
	}
	before := consoleTestPending(conin)
	release()
	// A second release, as Session.ReleaseConsole then Close make, does nothing.
	release()
	after := consoleTestPending(conin)
	var restored, outRestored uint32
	if err := windows.GetConsoleMode(conin, &restored); err != nil {
		fail("console mode after: %v", err)
	}
	if err := windows.GetConsoleMode(conout, &outRestored); err != nil {
		fail("console output mode after: %v", err)
	}
	fmt.Printf("pending-before=%d pending-after=%d mode-kept=%t out-mode-kept=%t\n", before, after, restored == mode, outRestored == outMode)
	os.Exit(0)
}

// consoleTestGuest runs in the container. It tries to queue keystrokes,
// without Enter, through its inherited stdin and through CONIN$. It turns
// line input and echo off, as a full-screen program does. It turns VT
// processing on and the newline's carriage return off on CONOUT$, and writes
// a VT query there, whose reply the console queues in the input.
func consoleTestGuest() {
	var records []consoleKeyRecord
	for _, r := range consoleTestInjectedText {
		records = append(records, consoleKeyRecord{EventType: 1, KeyDown: 1, Repeat: 1, Char: uint16(r)})
	}
	writeInput := func(h windows.Handle) bool {
		var written uint32
		ok, _, _ := procWriteConsoleInputTest.Call(uintptr(h), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&written)))
		return ok != 0 && written > 0
	}
	stdin := windows.Handle(os.Stdin.Fd())
	written := writeInput(stdin)
	if h, err := consoleTestOpenInput(); err == nil {
		written = writeInput(h) || written
		windows.CloseHandle(h)
	}
	if written {
		fmt.Println("guest-write-input=allowed")
	} else {
		fmt.Println("guest-write-input=refused")
	}
	if err := windows.SetConsoleMode(stdin, windows.ENABLE_WINDOW_INPUT); err != nil {
		fmt.Printf("guest-mode=%v\n", err)
	}
	out, err := consoleTestOpen("CONOUT$")
	if err != nil {
		fmt.Printf("guest-query=%v\n", err)
		os.Exit(0)
	}
	var mode, n uint32
	if windows.GetConsoleMode(out, &mode) == nil {
		windows.SetConsoleMode(out, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING|windows.DISABLE_NEWLINE_AUTO_RETURN)
	}
	query, _ := windows.UTF16FromString("\x1b[6n\x1b[c")
	if err := windows.WriteConsole(out, &query[0], uint32(len(query)-1), &n, nil); err != nil {
		fmt.Printf("guest-query=%v\n", err)
	}
	os.Exit(0)
}

func consoleTestOpenInput() (windows.Handle, error) { return consoleTestOpen("CONIN$") }

func consoleTestOpen(device string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(device)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

func consoleTestPending(h windows.Handle) int {
	var n uint32
	if err := windows.GetNumberOfConsoleInputEvents(h, &n); err != nil {
		return -1
	}
	return int(n)
}

// consoleTestEnvironment is this process's environment without the test's
// own role variables.
func consoleTestEnvironment() []string {
	var env []string
	for _, item := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(item), "OA_SERVE_CONSOLE_TEST_") {
			env = append(env, item)
		}
	}
	return env
}

// consoleTestContainer creates an AppContainer profile for this test alone,
// deleted when the test ends, and returns its SID.
func consoleTestContainer(t *testing.T) *windows.SID {
	t.Helper()
	name := fmt.Sprintf("oa.test.serve.console.%d", os.Getpid())
	n, _ := windows.UTF16PtrFromString(name)
	var sid *windows.SID
	hr, _, _ := procCreateProfileTest.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if uint32(hr) == 0x800700B7 { // already exists: a crashed earlier run of this process id
		hr, _, _ = procDeriveProfileSIDTest.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	}
	if hr != 0 {
		t.Fatalf("the test profile: HRESULT 0x%08X", uint32(hr))
	}
	copied, err := sid.Copy()
	if err != nil {
		t.Fatal(err)
	}
	windows.FreeSid(sid)
	t.Cleanup(func() {
		if hr, _, _ := procDeleteProfileTest.Call(uintptr(unsafe.Pointer(n))); hr != 0 {
			t.Errorf("delete the test profile: HRESULT 0x%08X", uint32(hr))
		}
	})
	return copied
}

// consoleTestGrantRead lets sid read and run what folder holds.
func consoleTestGrantRead(t *testing.T, folder string, sid *windows.SID) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, AccessMode: windows.GRANT_ACCESS,
		Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid)},
	}}, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
