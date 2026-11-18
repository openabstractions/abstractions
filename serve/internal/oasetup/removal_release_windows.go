package oasetup

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	identity "github.com/openabstractions/abstraction-identity"
)

const (
	RemovalReleaseBudget  = 20 * time.Second
	removalReleaseFirst   = 250 * time.Millisecond
	removalReleaseLongest = 4 * time.Second
	RmService             = 3
	RmCritical            = 1000
	rmMaxRemovalHolders   = 64
)

type RemovalHolder struct {
	Pid     uint32
	Name    string
	AppType uint32
	Image   string
}

// RemovalRestartSentence is the plain line a person reads when a holder
// outlasts the wait.
func RemovalRestartSentence(held []RemovalHolder) string {
	name := ""
	for _, holder := range held {
		if holder.Name != "" {
			name = holder.Name
			break
		}
	}
	if name == "" {
		return "Another program is using OpenAbstractions files. Restart your computer to finish removing OpenAbstractions."
	}
	return name + " is using OpenAbstractions files. Restart your computer to finish removing OpenAbstractions."
}

// RemovalBlockers keeps the holders Restart Manager will not close: services
// and critical processes outside the installation folder, other than this
// process, which Restart Manager reports as critical to itself.
func RemovalBlockers(holders []RemovalHolder, folder string) []RemovalHolder {
	var blockers []RemovalHolder
	for _, holder := range holders {
		if holder.AppType != RmService && holder.AppType != RmCritical || holder.Pid == uint32(os.Getpid()) {
			continue
		}
		if holder.Image != "" && WithinFolder(holder.Image, folder) {
			continue
		}
		blockers = append(blockers, holder)
	}
	return blockers
}

func WithinFolder(path, folder string) bool {
	path, folder = filepath.Clean(path), filepath.Clean(folder)
	return identity.SamePathName(path, folder) || identity.PathNameWithin(path, folder)
}

// AwaitRemovalRelease asks for the holders of files until no blocker remains
// or the budget ends, and returns the blockers still holding files then.
func AwaitRemovalRelease(ctx context.Context, folder string, files []string,
	holders func([]string) ([]RemovalHolder, error), sleep func(context.Context, time.Duration) bool) ([]RemovalHolder, error) {
	if len(files) == 0 {
		return nil, nil
	}
	wait := removalReleaseFirst
	for {
		found, err := holders(files)
		if err != nil {
			return nil, err
		}
		blockers := RemovalBlockers(found, folder)
		if len(blockers) == 0 {
			return nil, nil
		}
		if !sleep(ctx, wait) {
			return blockers, nil
		}
		if wait *= 2; wait > removalReleaseLongest {
			wait = removalReleaseLongest
		}
	}
}

// InstalledFiles lists the regular files under folder. An unreadable entry is
// skipped: the wait is advice, never a refusal.
func InstalledFiles(folder string) []string {
	var files []string
	//unchecked: the walk callback skips every unreadable entry, and a partial list only shortens the advisory wait
	_ = filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	return files
}

var (
	removalRestartManager = windows.NewLazySystemDLL("rstrtmgr.dll")
	removalRmStart        = removalRestartManager.NewProc("RmStartSession")
	removalRmEnd          = removalRestartManager.NewProc("RmEndSession")
	removalRmRegister     = removalRestartManager.NewProc("RmRegisterResources")
	removalRmGetList      = removalRestartManager.NewProc("RmGetList")
)

type removalRmUniqueProcess struct {
	PID   uint32
	Start windows.Filetime
}

type removalRmProcessInfo struct {
	Process     removalRmUniqueProcess
	AppName     [256]uint16
	ServiceName [64]uint16
	AppType     uint32
	AppStatus   uint32
	Session     uint32
	Restartable int32
}

// RestartManagerHolders asks Restart Manager, as Windows Installer does,
// which processes hold any of files.
func RestartManagerHolders(files []string) ([]RemovalHolder, error) {
	var session uint32
	var key [33]uint16
	//unchecked: Restart Manager returns its error code in r, which is checked; err is GetLastError
	if r, _, _ := removalRmStart.Call(uintptr(unsafe.Pointer(&session)), 0, uintptr(unsafe.Pointer(&key[0]))); r != 0 {
		return nil, fmt.Errorf("Restart Manager session: %w", windows.Errno(r))
	}
	defer removalRmEnd.Call(uintptr(session))
	names := make([]*uint16, 0, len(files))
	for _, file := range files {
		name, err := windows.UTF16PtrFromString(file)
		if err != nil {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, nil
	}
	//unchecked: Restart Manager returns its error code in r, which is checked; err is GetLastError
	if r, _, _ := removalRmRegister.Call(uintptr(session), uintptr(len(names)), uintptr(unsafe.Pointer(&names[0])), 0, 0, 0, 0); r != 0 {
		return nil, fmt.Errorf("Restart Manager registration: %w", windows.Errno(r))
	}
	info := make([]removalRmProcessInfo, rmMaxRemovalHolders)
	var needed, reasons uint32
	count := uint32(len(info))
	//unchecked: Restart Manager returns its error code in r, which is checked; err is GetLastError
	r, _, _ := removalRmGetList.Call(uintptr(session), uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&count)),
		uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&reasons)))
	if r == uintptr(windows.ERROR_MORE_DATA) {
		count = uint32(len(info))
	} else if r != 0 {
		return nil, fmt.Errorf("Restart Manager list: %w", windows.Errno(r))
	}
	if count > uint32(len(info)) {
		count = uint32(len(info))
	}
	holders := make([]RemovalHolder, 0, count)
	for _, entry := range info[:count] {
		holders = append(holders, RemovalHolder{Pid: entry.Process.PID, Name: windows.UTF16ToString(entry.AppName[:]),
			AppType: entry.AppType, Image: processImage(entry.Process.PID)})
	}
	return holders, nil
}

// processImage is a process's program path, or "" when this caller cannot
// read it.
func processImage(pid uint32) string {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size) != nil {
		return ""
	}
	return windows.UTF16ToString(buffer[:size])
}

var removalMessageBox = windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")

// ServiceAwaitRelease runs before Windows Installer's InstallValidate on a
// removal. It always succeeds: the removal goes on, and when a holder stays
// the person reads that a restart finishes it. A full installer window
// (UILevel 5) shows the sentence; every run writes it to the output and to
// installer-actions.txt.
func ServiceAwaitRelease(request ServiceRequest, output io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), RemovalReleaseBudget)
	defer cancel()
	held, err := AwaitRemovalRelease(ctx, request.Folder, InstalledFiles(request.Folder), RestartManagerHolders, SleepContext)
	if err != nil {
		appendInstallerAction(InstallerActionsPath, request.Scope, time.Now().UTC().Format(time.RFC3339)+
			" service await-release --"+request.Scope+": "+strings.Join(strings.Fields(err.Error()), " ")+"\n")
		return nil
	}
	if len(held) == 0 {
		return printLine(output, "no other program holds the installation's files")
	}
	sentence := RemovalRestartSentence(held)
	appendInstallerAction(InstallerActionsPath, request.Scope, time.Now().UTC().Format(time.RFC3339)+
		" service await-release --"+request.Scope+": "+sentence+"\n")
	if request.UiLevel == "5" {
		text, _ := windows.UTF16PtrFromString(sentence)
		title, _ := windows.UTF16PtrFromString("OpenAbstractions")
		//unchecked: the sentence is also printed and written to installer-actions.txt; a box that cannot show loses nothing
		removalMessageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), uintptr(windows.MB_OK|windows.MB_ICONINFORMATION))
	}
	return printLine(output, sentence)
}
