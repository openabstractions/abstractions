//go:build windows

package win

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var testCoUninitialize = ole32.NewProc("CoUninitialize")

// Security 2026-12-22 (ruling e463b6cc54, section 1.6): whatever WEBVIEW2_
// variable the Panel was started with, its browser runs from the installed
// runtime's folder, with the Panel's user data folder and no argument of
// anyone else's. The test starts the environment the Panel starts, which
// opens no window.
func TestPanelBrowserRunsFromTheInstalledRuntimeWhateverItsEnvironment(t *testing.T) {
	if !WebView2Available() {
		t.Skip("WebView2 Runtime is not installed")
	}
	installed := filepath.Dir(filepath.Dir(filepath.Dir(webviewRuntime.dll.Name)))
	foreign := t.TempDir()
	for name, value := range map[string]string{
		"WEBVIEW2_BROWSER_EXECUTABLE_FOLDER":    foreign,
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS": "--remote-debugging-port=0 --oa-foreign-argument",
		"WEBVIEW2_USER_DATA_FOLDER":             foreign,
		"WEBVIEW2_RELEASE_CHANNELS":             "0,1,2,3",
		"WEBVIEW2_CHANNEL_SEARCH_KIND":          "1",
		"WEBVIEW2_RELEASE_CHANNEL_PREFERENCE":   "1",
		"WEBVIEW2_PIPE_FOR_SCRIPT_DEBUGGER":     "oa-foreign-pipe",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			data := t.TempDir()
			image, commandLine := startTestBrowser(t, data)
			if !strings.EqualFold(image, filepath.Join(installed, "msedgewebview2.exe")) {
				t.Errorf("the browser runs from %s; the installed runtime is %s", image, installed)
			}
			lower := strings.ToLower(commandLine)
			for _, foreignPart := range []string{"oa-foreign", "remote-debugging", strings.ToLower(foreign)} {
				if strings.Contains(lower, foreignPart) {
					t.Errorf("the browser command line carries %q: %s", foreignPart, commandLine)
				}
			}
			if !strings.Contains(lower, strings.ToLower(data)) {
				t.Errorf("the browser command line lacks the Panel's data folder %s: %s", data, commandLine)
			}
			if _, set := os.LookupEnv(name); set {
				t.Errorf("%s is still set in the Panel process", name)
			}
		})
	}
}

// startTestBrowser opens a browser through startWebView2Environment, the
// Panel's own start, checks it the way the Panel does, and returns the
// image path and command line of the browser process.
func startTestBrowser(t *testing.T, data string) (image, commandLine string) {
	withTestBrowser(t, data, func(handler *environmentCompletedHandler) (func(), error) {
		return startWebView2Environment(data, "FFF3F3F3", handler)
	}, func(webview *coreWebView2, pid uint32, err error) {
		if err != nil {
			t.Fatal(err)
		}
		if err := webviewOwnsBrowser(webview); err != nil {
			t.Fatal(err)
		}
		image, commandLine = processImage(t, pid), processCommandLine(pid)
	})
	return image, commandLine
}

// withTestBrowser starts an environment with start and a controller in a
// window that is never shown: WebView2 starts the browser process for the
// first controller. It hands use the page, its browser process and any
// failure, on the same thread, then closes the controller, releases the
// environment and ends the browser and its children when this process
// started them. Every wait ends at the test's deadline.
func withTestBrowser(t *testing.T, data string, start func(*environmentCompletedHandler) (func(), error), use func(webview *coreWebView2, pid uint32, err error)) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, _ := coInitializeEx.Call(0, coinitApartmentThreaded); int32(r) < 0 { //unchecked: the HRESULT in r1 is the answer
		t.Fatalf("CoInitializeEx: %#x", uint32(r))
	}
	defer testCoUninitialize.Call() //unchecked: CoUninitialize returns nothing
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hidden, _, _ := createWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0x80000000, 0, 0, 640, 480, 0, 0, 0, 0) //unchecked: a zero window is checked on the next line; WS_POPUP without WS_VISIBLE
	if hidden == 0 {
		t.Fatal("CreateWindowEx returned no window")
	}
	defer destroyWindowProc.Call(hidden) //unchecked: the test window

	var env *coreWebView2Environment
	var controller *coreWebView2Controller
	var failed error
	done := false
	controllerHandler := &controllerCompletedHandler{vtbl: &handlerVtbl{
		iUnknownVtbl: constUnknown(iidControllerCompleted),
		Invoke: comProc(syscall.NewCallback(func(this, hr uintptr, c *coreWebView2Controller) uintptr {
			done = true
			if int32(hr) < 0 || c == nil {
				failed = fmt.Errorf("controller creation: %#x", uint32(hr))
				return 0
			}
			c.vtbl.AddRef.call(uintptr(unsafe.Pointer(c)))
			controller = c
			return 0
		})),
	}}
	environmentHandler := &environmentCompletedHandler{vtbl: &handlerVtbl{
		iUnknownVtbl: constUnknown(iidEnvironmentCompleted),
		Invoke: comProc(syscall.NewCallback(func(this, hr uintptr, e *coreWebView2Environment) uintptr {
			if int32(hr) < 0 || e == nil {
				done, failed = true, fmt.Errorf("environment creation: %#x", uint32(hr))
				return 0
			}
			e.vtbl.AddRef.call(uintptr(unsafe.Pointer(e)))
			env = e
			if hr := e.vtbl.CreateCoreWebView2Controller.call(uintptr(unsafe.Pointer(e)), hidden, uintptr(unsafe.Pointer(controllerHandler))); int32(hr) < 0 {
				done, failed = true, fmt.Errorf("CreateCoreWebView2Controller: %#x", uint32(hr))
			}
			return 0
		})),
	}}
	restore, err := start(environmentHandler)
	defer restore()
	if err != nil {
		t.Fatal(err)
	}
	pumpUntil(t, func() bool { return done })

	var webview *coreWebView2
	var pid uint32
	if failed == nil {
		if hr := controller.vtbl.GetCoreWebView2.call(uintptr(unsafe.Pointer(controller)), uintptr(unsafe.Pointer(&webview))); int32(hr) < 0 || webview == nil {
			failed = fmt.Errorf("GetCoreWebView2: %#x", uint32(hr))
		} else if hr := webview.vtbl.GetBrowserProcessID.call(uintptr(unsafe.Pointer(webview)), uintptr(unsafe.Pointer(&pid))); int32(hr) < 0 {
			failed = fmt.Errorf("GetBrowserProcessId: %#x", uint32(hr))
		}
	}
	ours := pid != 0 && startedByThisProcess(pid) == nil
	defer func() {
		if controller != nil {
			controller.vtbl.Close.call(uintptr(unsafe.Pointer(controller)))
			controller.vtbl.Release.call(uintptr(unsafe.Pointer(controller)))
		}
		if env != nil {
			env.vtbl.Release.call(uintptr(unsafe.Pointer(env)))
		}
		if ours {
			endProcessTree(t, pid)
		}
	}()
	use(webview, pid, failed)
}

// pumpUntil dispatches this thread's messages until done reports true, or
// fails the test at its deadline.
func pumpUntil(t *testing.T, done func() bool) {
	if deadline, ok := t.Deadline(); ok {
		thread := windows.GetCurrentThreadId()
		timer := time.AfterFunc(time.Until(deadline), func() {
			testPostThreadMessage.Call(uintptr(thread), 0x0012, 0, 0) //unchecked: WM_QUIT ends the loop below; a failed post leaves go test's own timeout
		})
		defer timer.Stop()
	}
	var m message
	for !done() {
		if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 { //unchecked: GetMessage answers in r1
			t.Fatal("the message loop ended before WebView2 answered")
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m))) //unchecked: never a failure
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))  //unchecked: never a failure
	}
}

var testPostThreadMessage = user32.NewProc("PostThreadMessageW")

// endProcessTree ends browser, which this process started, and every
// browser process it started, by process ID, and waits until each exited.
func endProcessTree(t *testing.T, browser uint32) {
	var handles []windows.Handle
	for _, pid := range append([]uint32{browser}, startedBy(t, browser)...) {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			continue // already gone
		}
		handles = append(handles, h)
	}
	wait := uint32(windows.INFINITE)
	if deadline, ok := t.Deadline(); ok {
		wait = uint32(max(time.Until(deadline).Milliseconds(), 0))
	}
	for _, h := range handles {
		windows.TerminateProcess(h, 0) //unchecked: a process that already exited is the outcome wanted
	}
	for _, h := range handles {
		if event, _ := windows.WaitForSingleObject(h, wait); event != windows.WAIT_OBJECT_0 {
			t.Errorf("a browser process did not end: wait answered %#x", event)
		}
		windows.CloseHandle(h) //unchecked: a process handle
	}
}

// startedBy lists the msedgewebview2.exe processes under parent, at any
// depth, that began after their parent did; a process ID alone may have
// been reused.
func startedBy(t *testing.T, parent uint32) []uint32 {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot) //unchecked: a snapshot handle
	children := map[uint32][]uint32{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "msedgewebview2.exe") {
			children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		}
	}
	var found []uint32
	queue := []uint32{parent}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		pStart, err := processStart(p)
		if err != nil {
			continue
		}
		for _, c := range children[p] {
			if cStart, err := processStart(c); err == nil && !cStart.Before(pStart) {
				found = append(found, c)
				queue = append(queue, c)
			}
		}
	}
	return found
}

func processImage(t *testing.T, pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h) //unchecked: a process handle
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		t.Fatal(err)
	}
	return windows.UTF16ToString(buf[:size])
}

// Security review 2026-12-22 (D1): WebView2 shares one browser among every
// host of a user data folder. A program of the account that started a
// browser on the Panel's folder with a debugging port never gets the
// Panel's page: WebView2 refuses the Panel's environment, or the Panel
// finds the browser is another program's and opens no page.
func TestPanelOpensNoPageInABrowserAnotherProgramStarted(t *testing.T) {
	if !WebView2Available() {
		t.Skip("WebView2 Runtime is not installed")
	}
	data := t.TempDir()
	host := exec.Command(os.Args[0], "-test.run=^TestForeignHostHoldsABrowser$", "-test.v")
	host.Env = append(os.Environ(), "OA_TEST_FOREIGN_BROWSER_DATA="+data, "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--remote-debugging-port=0 --oa-foreign-argument")
	stdin, err := host.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := host.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	defer host.Wait()   //unchecked: the host ends when its stdin closes; its outcome is not this test's
	defer stdin.Close() //unchecked: closing the pipe is the host's signal to end
	var foreign uint32
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if _, err := fmt.Sscanf(lines.Text(), "foreign browser %d", &foreign); err == nil {
			break
		}
	}
	if foreign == 0 {
		t.Fatal("the foreign host reported no browser")
	}
	t.Logf("foreign browser %d: %s", foreign, processCommandLine(foreign))
	if err := startedByThisProcess(foreign); err == nil {
		t.Fatal("the Panel's check took the foreign host's browser for its own")
	}

	withTestBrowser(t, data, func(handler *environmentCompletedHandler) (func(), error) {
		return startWebView2Environment(data, "FFF3F3F3", handler)
	}, func(webview *coreWebView2, pid uint32, err error) {
		if err != nil {
			t.Logf("WebView2 refused the Panel's environment: %v", err)
			return
		}
		t.Logf("the Panel's page runs in browser %d (foreign %d): %s", pid, foreign, processCommandLine(pid))
		ownErr := webviewOwnsBrowser(webview)
		if pid == foreign && ownErr == nil {
			t.Fatal("the Panel accepted the foreign browser")
		}
		if pid != foreign && ownErr != nil {
			t.Fatalf("the Panel refused its own browser: %v", ownErr)
		}
		if ownErr == nil && strings.Contains(processCommandLine(pid), "remote-debugging") {
			t.Fatalf("the Panel's browser carries a debugging port: %s", processCommandLine(pid))
		}
	})
}

// TestForeignHostHoldsABrowser is the other program of
// TestPanelOpensNoPageInABrowserAnotherProgramStarted. It starts a browser
// on the folder named by OA_TEST_FOREIGN_BROWSER_DATA with its environment
// as given, reports the browser's process ID and holds it until its stdin
// closes.
func TestForeignHostHoldsABrowser(t *testing.T) {
	data := os.Getenv("OA_TEST_FOREIGN_BROWSER_DATA")
	if data == "" {
		t.Skip("runs as the foreign host of another test")
	}
	withTestBrowser(t, data, func(handler *environmentCompletedHandler) (func(), error) {
		proc, err := webviewCreateProc()
		if err != nil {
			return func() {}, err
		}
		path, err := syscall.UTF16PtrFromString(data)
		if err != nil {
			return func() {}, err
		}
		if hr, _, _ := proc.Call(1, 0, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(handler))); int32(hr) < 0 { //unchecked: HRESULT is the result
			return func() {}, fmt.Errorf("CreateWebViewEnvironmentWithOptionsInternal: %#x", uint32(hr))
		}
		return func() {}, nil
	}, func(webview *coreWebView2, pid uint32, err error) {
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("foreign browser %d\n", pid)
		var closed atomic.Bool
		thread := windows.GetCurrentThreadId()
		go func() {
			io.Copy(io.Discard, os.Stdin) //unchecked: any end of stdin is the signal
			closed.Store(true)
			testPostThreadMessage.Call(uintptr(thread), 0x0400, 0, 0) //unchecked: WM_USER wakes the loop
		}()
		pumpUntil(t, closed.Load)
	})
}

// Any program of the account writes HKCU. With a machine-wide runtime
// registered, a per-user registration never names the Panel's runtime.
func TestPanelRuntimeComesFromTheMachineRegistration(t *testing.T) {
	machine := []webviewRegistration{{location: `C:\Program Files (x86)\Microsoft\EdgeWebView\Application`, version: "143.0.3650.96"}}
	user := []webviewRegistration{{location: `C:\Users\person\AppData\Local\foreign`, version: "999.0.0.1"}}
	for _, path := range webviewRuntimeCandidates(machine, user, "amd64") {
		if strings.Contains(path, "foreign") {
			t.Fatalf("a per-user registration named the runtime: %s", path)
		}
	}
	if got := webviewRuntimeCandidates(nil, user, "amd64"); len(got) != 1 || !strings.Contains(got[0], "foreign") {
		t.Fatalf("without a machine-wide runtime the per-user one is the runtime, got %q", got)
	}
}

// Administrator policies stay valid, and each one that names the Panel or
// every app reaches the log with its name and value.
func TestWebView2PoliciesAreLoggedByNameAndValue(t *testing.T) {
	lines := webviewPolicies("panel.exe", func(root registry.Key, setting, name string) (string, bool) {
		if root == registry.CURRENT_USER && setting == "AdditionalBrowserArguments" && name == "panel.exe" {
			return "--remote-debugging-port=9222", true
		}
		return "", false
	})
	if len(lines) != 1 || !strings.Contains(lines[0], `HKCU\Software\Policies\Microsoft\Edge\WebView2\AdditionalBrowserArguments "panel.exe"="--remote-debugging-port=9222"`) {
		t.Fatalf("%q", lines)
	}
}
