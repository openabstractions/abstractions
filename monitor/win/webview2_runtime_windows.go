//go:build windows

package win

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const webviewClientKey = `SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
const webviewCreateExport = "CreateWebViewEnvironmentWithOptionsInternal"

var webviewRuntime struct {
	sync.Once
	dll    *windows.DLL
	create *windows.Proc
	err    error
}

// webviewRegistration is one Evergreen runtime registration: the
// EdgeUpdate client key's "location" and "pv" values.
type webviewRegistration struct {
	location, version string
}

// installedWebViewPaths reads the Evergreen registration. It never searches
// PATH, the working directory, or other applications' private runtimes.
func installedWebViewPaths() []string {
	return webviewRuntimeCandidates(readWebViewRegistrations(registry.LOCAL_MACHINE), readWebViewRegistrations(registry.CURRENT_USER), runtime.GOARCH)
}

// webviewRuntimeCandidates lists the runtime DLLs the Panel may load. A
// machine-wide registration lives in HKLM, which only an administrator
// writes, and its runtime in Program Files. Any program of the account can
// write HKCU, so a per-user registration is a candidate only on a machine
// with no machine-wide one; the Panel then logs the folder it loads from.
func webviewRuntimeCandidates(machine, user []webviewRegistration, arch string) []string {
	registrations := machine
	if len(registrations) == 0 {
		registrations = user
	}
	var paths []string
	for _, r := range registrations {
		path, err := webviewRuntimePath(r.location, r.version, arch)
		if err != nil {
			continue
		}
		if len(machine) == 0 {
			slog.Info("the Panel uses the per-user runtime HKCU\\{webview_client_key} location={location} pv={version}; this PC registers no runtime for all users", "component", "WebView2", "webview_client_key", webviewClientKey, "location", r.location, "version", r.version)
		}
		paths = append(paths, path)
	}
	return paths
}

func readWebViewRegistrations(root registry.Key) []webviewRegistration {
	var found []webviewRegistration
	for _, view := range []uint32{registry.WOW64_32KEY, registry.WOW64_64KEY} {
		key, err := registry.OpenKey(root, webviewClientKey, registry.QUERY_VALUE|view)
		if err != nil {
			continue
		}
		location, _, locErr := key.GetStringValue("location")
		version, _, verErr := key.GetStringValue("pv")
		closeErr := key.Close()
		if locErr != nil || verErr != nil || closeErr != nil {
			continue
		}
		found = append(found, webviewRegistration{location: location, version: version})
	}
	return found
}

func webviewRuntimePath(location, version, arch string) (string, error) {
	if !filepath.IsAbs(location) {
		return "", errors.New("WebView2 location must be absolute")
	}
	parts := strings.Split(version, ".")
	if len(parts) != 4 {
		return "", errors.New("invalid WebView2 version")
	}
	for _, part := range parts {
		if part == "" {
			return "", errors.New("invalid WebView2 version")
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return "", errors.New("invalid WebView2 version")
			}
		}
	}
	platform := map[string]string{"amd64": "x64", "386": "x86", "arm64": "arm64"}[arch]
	if platform == "" {
		return "", errors.New("unsupported WebView2 architecture")
	}
	return filepath.Join(location, version, "EBWebView", platform, "EmbeddedBrowserWebView.dll"), nil
}

// Microsoft's documented runtime export avoids redistributing a loader DLL.
// It may change in future runtimes; failing to find it preserves the browser
// fallback. DLL dependencies resolve within the installation and System32.
// https://learn.microsoft.com/microsoft-edge/webview2/reference/win32/webview2-idl#createwebviewenvironmentwithoptionsinternal
func webviewCreateProc() (*windows.Proc, error) {
	webviewRuntime.Do(func() {
		webviewRuntime.err = errors.New("installed WebView2 runtime not found")
		for _, path := range installedWebViewPaths() {
			if info, err := os.Stat(path); err != nil || info.IsDir() {
				continue
			}
			handle, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
			if err != nil {
				webviewRuntime.err = err
				continue
			}
			dll := &windows.DLL{Name: path, Handle: handle}
			proc, err := dll.FindProc(webviewCreateExport)
			if err != nil {
				webviewRuntime.err = errors.Join(err, dll.Release())
				continue
			}
			webviewRuntime.dll, webviewRuntime.create, webviewRuntime.err = dll, proc, nil
			return
		}
	})
	if webviewRuntime.err != nil {
		return nil, fmt.Errorf("WebView2 runtime: %w", webviewRuntime.err)
	}
	return webviewRuntime.create, nil
}

// WebView2Available checks the runtime registration, loads its DLL and resolves
// the entry point. It does not create a browser process or a profile.
func WebView2Available() bool {
	_, err := webviewCreateProc()
	return err == nil
}

// webviewPolicyKey holds the WebView2 policies Microsoft documents for
// CreateCoreWebView2EnvironmentWithOptions, one key per setting, one value
// per app (the process's file name, or * for every app).
const webviewPolicyKey = `Software\Policies\Microsoft\Edge\WebView2`

var webviewPolicySettings = []string{"BrowserExecutableFolder", "AdditionalBrowserArguments", "UserDataFolder", "ReleaseChannels", "ChannelSearchKind"}

// logWebView2Policies logs every WebView2 policy value that names this
// process or every app. An administrator or Group Policy writes these keys,
// in HKCU as well as HKLM (the account itself may only read
// HKCU\Software\Policies), and the Panel keeps them.
func logWebView2Policies() {
	exe, err := os.Executable()
	if err != nil {
		slog.Warn("could not name this program to read its policies: {cause}", "component", "WebView2", "cause", err)
		return
	}
	for _, line := range webviewPolicies(filepath.Base(exe), readWebViewPolicy) {
		slog.Info("a WebView2 policy applies to the Panel", "component", "WebView2", "policy", line)
	}
}

// webviewPolicies are the log lines for the policy values read finds for
// app or *.
func webviewPolicies(app string, read func(root registry.Key, setting, name string) (string, bool)) []string {
	var lines []string
	for _, root := range []struct {
		key  registry.Key
		name string
	}{{registry.LOCAL_MACHINE, "HKLM"}, {registry.CURRENT_USER, "HKCU"}} {
		for _, setting := range webviewPolicySettings {
			for _, name := range []string{app, "*"} {
				if value, ok := read(root.key, setting, name); ok {
					lines = append(lines, fmt.Sprintf("WebView2: administrator policy %s\\%s\\%s %q=%q applies to the Panel's browser", root.name, webviewPolicyKey, setting, name, value))
				}
			}
		}
	}
	return lines
}

func readWebViewPolicy(root registry.Key, setting, name string) (string, bool) {
	key, err := registry.OpenKey(root, webviewPolicyKey+`\`+setting, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer key.Close() //unchecked: a read-only key; closing cannot change the value already read
	value, _, err := key.GetStringValue(name)
	if err != nil {
		number, _, numErr := key.GetIntegerValue(name)
		if numErr != nil {
			return "", false
		}
		return fmt.Sprint(number), true
	}
	return value, true
}

// startedByThisProcess reports an error unless pid names a process whose
// parent is this process and which began after this process did; a
// process ID alone may have been reused.
func startedByThisProcess(pid uint32) error {
	parent, err := parentProcess(pid)
	if err != nil {
		return err
	}
	if parent != uint32(os.Getpid()) {
		return fmt.Errorf("another program (process %d) started it", parent)
	}
	began, err := processStart(pid)
	if err != nil {
		return err
	}
	self, err := processStart(uint32(os.Getpid()))
	if err != nil {
		return err
	}
	if began.Before(self) {
		return errors.New("it began before the Panel did")
	}
	return nil
}

func parentProcess(pid uint32) (uint32, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(snapshot) //unchecked: a snapshot handle; the entries are already read
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == pid {
			return entry.ParentProcessID, nil
		}
	}
	return 0, fmt.Errorf("process %d is not running", pid)
}

func processStart(pid uint32) (time.Time, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}, err
	}
	defer windows.CloseHandle(h) //unchecked: a process handle opened for this read
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, created.Nanoseconds()), nil
}

// processCommandLine is pid's command line for a log line, or the reason
// it could not be read.
func processCommandLine(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "(unreadable: " + err.Error() + ")"
	}
	defer windows.CloseHandle(h) //unchecked: a process handle opened for this read
	buf := make([]byte, 1<<16)
	var size uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &size); err != nil {
		return "(unreadable: " + err.Error() + ")"
	}
	return (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
}
