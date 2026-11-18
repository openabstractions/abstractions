package oasetup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// This is the installer's existing OA component set: OA's programs, then its
// helpers and predecessor supervisor names. A basename only narrows
// inspection; file identity admits a process. Copies outside the installed
// folders are not admitted by name.
var UpgradeProcessNames = append(OaProgramFiles(append(OaProgramStems, OaWindowlessStem)), upgradeHelperNames...)

var upgradeHelperNames = []string{
	"inventoryd.exe", "modelhostd.exe", "lemonaded.exe", "openabstractions-mcp.exe", "modelpack.exe",
	"openabstractions-system.exe", "thenoise-provider.exe", "pytorchd.exe", "jobd.exe", "jobdw.exe",
	"residencyd.exe",
}

// upgradeRunningPrograms are the programs a person keeps open across an
// update: the Panel and the core's chat helper. The begin step moves their
// files aside and leaves them running; a removal, or an update that cannot
// move them, stops them with the rest.
var upgradeRunningPrograms = []string{OaPanelProgramStem + ".exe", "openabstractions-mcp.exe"}

// UpgradeKeptRunning names the programs a begin step leaves running. Setup's
// early step keeps both and the package's own begin step decides. That step
// keeps each one it can move aside: the tools folder is held and an earlier
// core package vouches for the program's bytes.
func UpgradeKeptRunning(command string, installed, toolsHeld bool, earlier UpgradeProgramOrigins) []string {
	if command != "begin-upgrade" {
		return nil
	}
	if installed {
		return upgradeRunningPrograms
	}
	if !toolsHeld {
		return nil
	}
	var kept []string
	for _, name := range upgradeRunningPrograms {
		if len(earlier[name]) != 0 {
			kept = append(kept, name)
		}
	}
	return kept
}

type UpgradeStopProcess interface {
	RequestClose() error
	Wait(time.Duration) (bool, error)
	Terminate() error
	Close() error
}

func HoldAndStopUpgradeAdmission(scope string, folders []string, holder ProcessIdentity, env ExclusionEnv,
	admit, stop func(context.Context, []string) error, chain ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if admit != nil {
		if err := admit(ctx, folders); err != nil {
			return fmt.Errorf("upgrade exclusion stage=read-only-admission scope=%s holder_pid=%d: %w", scope, holder.PID, err)
		}
	}
	if err := env.BeginContext(ctx, scope, folders, holder, chain...); err != nil {
		return fmt.Errorf("upgrade exclusion stage=hold scope=%s holder_pid=%d folders=%q: %w", scope, holder.PID, folders, err)
	}
	if err := stop(ctx, folders); err != nil {
		return fmt.Errorf("upgrade exclusion stage=stop scope=%s holder_pid=%d folders=%q: %w", scope, holder.PID, folders, err)
	}
	return nil
}

func StopUpgradeProcesses(ctx context.Context, folders []string, census func([]string) ([]UpgradeStopProcess, error)) error {
	// Rescan after exit so a late activation cannot be mistaken for quiescence.
	for pass := 0; pass < 3; pass++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		processes, err := census(folders)
		if err != nil {
			return err
		}
		if len(processes) == 0 {
			return nil
		}
		var failure error
		for _, process := range processes {
			if err := ctx.Err(); err != nil {
				failure = errors.Join(failure, err, process.Close())
				continue
			}
			// A cooperative close may be unavailable for a console helper. The
			// same retained handle is the only permitted fallback target.
			_ = process.RequestClose()
			exited, err := process.Wait(UpgradeWait(ctx, upgradeCloseWait))
			if err == nil && !exited && ctx.Err() == nil {
				err = process.Terminate()
				if err == nil {
					exited, err = process.Wait(UpgradeWait(ctx, upgradeExitWait))
				} else if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					// Windows refuses termination of a process that is already
					// exiting. A process with open pipes to agents can take seconds
					// to finish its exit, so await the exit signal on this same
					// retained handle within the termination budget.
					var waitErr error
					exited, waitErr = process.Wait(UpgradeWait(ctx, upgradeExitWait))
					if exited && waitErr == nil {
						err = nil
					} else {
						err = errors.Join(err, waitErr)
					}
				}
			}
			if err == nil && !exited {
				err = errors.New("installed OA process did not exit before file replacement")
			}
			failure = errors.Join(failure, err, process.Close())
		}
		if failure != nil {
			return failure
		}
	}
	return errors.New("installed OA processes kept restarting during upgrade exclusion")
}

// upgradeCloseWait is the longest wait for a program asked to close, and
// upgradeExitWait the longest wait for one ended to exit; a caller's
// deadline cuts both.
const (
	upgradeCloseWait = 2 * time.Second
	upgradeExitWait  = 5 * time.Second
)

// UpgradeWait is maximum, cut to the time left on ctx and never negative.
func UpgradeWait(ctx context.Context, maximum time.Duration) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		maximum = min(maximum, time.Until(deadline))
	}
	return max(0, maximum)
}

// WaitMilliseconds is budget as Windows takes it. A negative budget is no
// wait; converted unchanged it would be one of about 49 days.
func WaitMilliseconds(budget time.Duration) uint32 {
	return uint32(max(0, budget) / time.Millisecond)
}

func InstalledUpgradeImage(image string, folders []string) (bool, error) {
	key, err := fileid.FileKey(image)
	if err != nil {
		return false, fmt.Errorf("read candidate file identity %q: %w", image, err)
	}
	for _, folder := range folders {
		for _, name := range UpgradeProcessNames {
			for _, expected := range upgradeProgramHomes(folder, name) {
				expectedKey, err := fileid.FileKey(expected)
				if errors.Is(err, os.ErrNotExist) {
					continue // Optional or predecessor component absent.
				}
				if err != nil {
					return false, fmt.Errorf("read installed file identity %q: %w", expected, err)
				}
				if key == expectedKey {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// movedUpgradeImage reports whether image is one of our programs in a
// program aside folder of folders, by file identity.
func movedUpgradeImage(image string, folders []string) (bool, error) {
	key, err := fileid.FileKey(image)
	if err != nil {
		return false, fmt.Errorf("read candidate file identity %q: %w", image, err)
	}
	for _, folder := range folders {
		for _, name := range movedStoppablePrograms {
			for _, moved := range upgradeProgramHomes(folder, name)[1:] {
				movedKey, err := fileid.FileKey(moved)
				if err != nil {
					continue
				}
				if key == movedKey {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// upgradeProgramHomes lists where an installed program of folder may run
// from: its tools name and each program aside folder an update moved it to.
func upgradeProgramHomes(folder, name string) []string {
	tools := filepath.Join(folder, "tools")
	homes := []string{filepath.Join(tools, name)}
	root := filepath.Join(tools, UpgradeProgramAsideFolder)
	entries, err := os.ReadDir(root)
	if err != nil {
		return homes
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 && validUpgradeAsideRecord(entry.Name()) {
			homes = append(homes, filepath.Join(root, entry.Name(), name))
		}
	}
	return homes
}

type NativeUpgradeProcess struct {
	Handle  windows.Handle
	Pid     uint32
	Image   string
	release func(windows.Handle) error
}

func (p *NativeUpgradeProcess) Problem(stage string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("upgrade census stage=%s pid=%d image=%q: %w", stage, p.Pid, p.Image, err)
}

func (p *NativeUpgradeProcess) Close() error {
	close := p.release
	if close == nil {
		close = windows.CloseHandle
	}
	return p.Problem("close-handle", close(p.Handle))
}

func (p *NativeUpgradeProcess) Terminate() error {
	return p.Problem("terminate-owned", windows.TerminateProcess(p.Handle, 0))
}

func (p *NativeUpgradeProcess) Wait(budget time.Duration) (bool, error) {
	status, err := windows.WaitForSingleObject(p.Handle, WaitMilliseconds(budget))
	if err != nil {
		return false, p.Problem("wait-owned", err)
	}
	if status != windows.WAIT_OBJECT_0 && status != uint32(windows.WAIT_TIMEOUT) {
		return false, p.Problem("wait-owned", fmt.Errorf("installed OA process wait returned %d", status))
	}
	return status == windows.WAIT_OBJECT_0, nil
}

func (p *NativeUpgradeProcess) RequestClose() error {
	enumerate := User32.NewProc("EnumWindows")
	windowPID := User32.NewProc("GetWindowThreadProcessId")
	var failure error
	callback := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var pid uint32
		windowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == p.Pid {
			if exited, err := p.Wait(0); err != nil {
				failure = err
			} else if !exited {
				if ok, _, err := PostMessage.Call(hwnd, WmClose, 0, 0); ok == 0 {
					failure = err
				}
			}
		}
		return 1
	})
	if ok, _, err := enumerate.Call(callback, 0); ok == 0 {
		return err
	}
	return failure
}

type UpgradeCandidate struct {
	PID    uint32 `json:"pid"`
	Name   string `json:"snapshot_name"`
	parent uint32
}

type UpgradeCensusObservation struct {
	UpgradeCandidate
	Image   string `json:"image,omitempty"`
	Created int64  `json:"created,omitempty"`
	Stage   string `json:"stage"`
	Error   string `json:"error,omitempty"`
}

type EarlyUpgradeCensus struct {
	Named, Admitted, Unrelated, exited int
}

func (c *EarlyUpgradeCensus) Observe(row UpgradeCensusObservation) {
	if !identity.SamePathName(row.Name, "openabstractions.exe") {
		return
	}
	c.Named++
	switch row.Stage {
	case "installed-stop-admitted":
		c.Admitted++
	case "unrelated-file":
		c.Unrelated++
	default:
		if row.Error == "" && (row.Stage == "gone-before-query" || strings.HasPrefix(row.Stage, "exited-")) {
			c.exited++
		}
	}
}

type EarlyUpgradeStop struct {
	Folders, Scans int
	HolderPID      uint32
	Guard          string
	Admission      EarlyUpgradeCensus
	Held           EarlyUpgradeCensus
}

func (r EarlyUpgradeStop) Summary() string {
	return fmt.Sprintf("folders=%d holder_pid=%d guard=%s held_scans=%d "+
		"admission_core_named=%d admission_core_admitted=%d admission_core_unrelated=%d admission_core_exited=%d "+
		"held_core_named=%d held_core_admitted=%d held_core_unrelated=%d held_core_exited=%d",
		r.Folders, r.HolderPID, r.Guard, r.Scans,
		r.Admission.Named, r.Admission.Admitted, r.Admission.Unrelated, r.Admission.exited,
		r.Held.Named, r.Held.Admitted, r.Held.Unrelated, r.Held.exited)
}

func EarlyUpgradeGuard(env ExclusionEnv, scope string, folders []string) (string, uint32) {
	record, _, err := env.Load(scope)
	if err != nil {
		return "unavailable", 0
	}
	if record == nil {
		return "absent", 0
	}
	for _, folder := range folders {
		if !containsFolder(record.Folders, folder) {
			return "incomplete", record.Installer.PID
		}
	}
	if !env.Alive(record.Installer, record.Begun) {
		return "inactive", record.Installer.PID
	}
	return "active", record.Installer.PID
}

type UpgradeCensusOps struct {
	List       func() ([]UpgradeCandidate, error)
	Open       func(uint32, uint32) (windows.Handle, error)
	Image      func(windows.Handle) (string, error)
	Created    func(windows.Handle) (int64, error)
	Exited     func(windows.Handle) (bool, error)
	SameObject func(windows.Handle, windows.Handle) (bool, error)
	Close      func(windows.Handle) error
	Classify   func(string, []string) (bool, error)
	// kept names the programs this census leaves running.
	Kept []string
}

func SystemUpgradeCensusOps() UpgradeCensusOps {
	return UpgradeCensusOps{
		List: UpgradeProcessSnapshot,
		Open: func(pid, access uint32) (windows.Handle, error) { return windows.OpenProcess(access, false, pid) },
		Image: func(handle windows.Handle) (string, error) {
			buffer := make([]uint16, windows.MAX_LONG_PATH)
			size := uint32(len(buffer))
			if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
				return "", err
			}
			return windows.UTF16ToString(buffer[:size]), nil
		},
		Created: HandleCreated,
		Exited: func(handle windows.Handle) (bool, error) {
			state, err := windows.WaitForSingleObject(handle, 0)
			if err != nil {
				return false, err
			}
			if state != windows.WAIT_OBJECT_0 && state != uint32(windows.WAIT_TIMEOUT) {
				return false, fmt.Errorf("unexpected wait state %d", state)
			}
			return state == windows.WAIT_OBJECT_0, nil
		},
		SameObject: func(a, b windows.Handle) (bool, error) {
			compare := windows.NewLazySystemDLL("kernelbase.dll").NewProc("CompareObjectHandles")
			if err := compare.Find(); err != nil {
				return false, err
			}
			same, _, _ := compare.Call(uintptr(a), uintptr(b))
			return same != 0, nil
		},
		Close:    windows.CloseHandle,
		Classify: InstalledUpgradeImage,
	}
}

func UpgradeProcessSnapshot() (result []UpgradeCandidate, failure error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("upgrade census stage=snapshot: %w", err)
	}
	defer func() {
		if err := windows.CloseHandle(snapshot); err != nil {
			failure = errors.Join(failure, fmt.Errorf("upgrade census stage=close-snapshot: %w", err))
		}
	}()
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		result = append(result, UpgradeCandidate{PID: entry.ProcessID, Name: windows.UTF16ToString(entry.ExeFile[:]), parent: entry.ParentProcessID})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("upgrade census stage=enumerate: %w", err)
	}
	return result, nil
}

func CensusUpgradeProcessesContext(ctx context.Context, folders []string, ops UpgradeCensusOps, observe func(UpgradeCensusObservation)) (result []UpgradeStopProcess, failure error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	candidates, err := ops.List()
	if err != nil {
		return nil, fmt.Errorf("upgrade census stage=snapshot: %w", err)
	}
	for _, candidate := range candidates {
		if candidate.PID == uint32(os.Getpid()) {
			continue
		}
		matched := false
		for _, name := range UpgradeProcessNames {
			matched = matched || identity.SamePathName(candidate.Name, name)
		}
		for _, name := range ops.Kept {
			matched = matched && !identity.SamePathName(candidate.Name, name)
		}
		if !matched {
			continue
		}
		process, row, err := AdmitUpgradeCandidateContext(ctx, candidate, folders, ops)
		if err != nil {
			row.Error = err.Error()
			failure = errors.Join(failure, err)
		}
		if observe != nil {
			observe(row)
		}
		if process != nil {
			result = append(result, process)
		}
	}
	if failure != nil {
		for _, process := range result {
			failure = errors.Join(failure, process.Close())
		}
		return nil, failure
	}
	return result, nil
}

func AdmitUpgradeCandidateContext(ctx context.Context, candidate UpgradeCandidate, folders []string, ops UpgradeCensusOps) (process *NativeUpgradeProcess, row UpgradeCensusObservation, failure error) {
	row.UpgradeCandidate = candidate
	stage := func(name string, err error) error {
		row.Stage = name
		return fmt.Errorf("upgrade census stage=%s pid=%d snapshot=%q image=%q: %w", name, candidate.PID, candidate.Name, row.Image, err)
	}
	// A failed initial open has no retained handle. Only a fresh snapshot with
	// this PID absent can establish that the candidate is gone.
	query, err := ops.Open(candidate.PID, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE)
	if err != nil {
		fresh, snapshotErr := ops.List()
		if snapshotErr == nil {
			gone := true
			for _, entry := range fresh {
				gone = gone && entry.PID != candidate.PID
			}
			if gone {
				row.Stage = "gone-before-query"
				return nil, row, nil
			}
		}
		failure = stage("open-query", errors.Join(err, snapshotErr))
		return nil, row, failure
	}
	defer func() {
		if err := ops.Close(query); err != nil {
			failure = errors.Join(failure, stage("close-query", err))
		}
		if failure != nil && process != nil {
			failure = errors.Join(failure, process.Close())
			process = nil
		}
	}()
	// A classification/read/right-acquisition race can be skipped only when
	// the original retained process object is signalled, never by error code.
	raceFailure := func(name string, err error) error {
		exited, waitErr := ops.Exited(query)
		if waitErr == nil && exited {
			row.Stage = "exited-during-" + name
			return nil
		}
		return stage(name, errors.Join(err, waitErr))
	}
	// Image metadata may become unavailable while Windows is still completing
	// process termination. Keep this exact query object and await metadata or its
	// exit signal within the caller's existing action budget. An error alone
	// never establishes that a process is gone or belongs to this installation.
	for _, metadata := range []struct {
		name string
		read func() error
	}{
		{"query-birth", func() error { var err error; row.Created, err = ops.Created(query); return err }},
		{"query-image", func() error { var err error; row.Image, err = ops.Image(query); return err }},
	} {
		exited, err := AwaitUpgradeMetadata(ctx, query, ops, metadata.read)
		if exited {
			row.Stage = "exited-during-" + metadata.name
			return nil, row, nil
		}
		if err != nil {
			failure = stage(metadata.name, err)
			return nil, row, failure
		}
	}
	admitted, err := ops.Classify(row.Image, folders)
	if err != nil {
		failure = raceFailure("classify-file", err)
		return nil, row, failure
	}
	if !admitted {
		row.Stage = "unrelated-file"
		return nil, row, nil
	}
	if exited, err := ops.Exited(query); err != nil {
		failure = stage("wait-before-stop-rights", err)
		return nil, row, failure
	} else if exited {
		row.Stage = "exited-before-stop-rights"
		return nil, row, nil
	}
	// Stop rights are requested only for an installed file identity. Keep the
	// query handle alive through PID/birth/object revalidation of the new handle.
	if err := ctx.Err(); err != nil {
		failure = stage("before-stop-rights", err)
		return nil, row, failure
	}
	stop, err := ops.Open(candidate.PID, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE)
	if err != nil {
		failure = raceFailure("open-stop-rights", err)
		return nil, row, failure
	}
	keep := false
	defer func() {
		if !keep {
			if err := ops.Close(stop); err != nil {
				failure = errors.Join(failure, stage("close-stop", err))
			}
		}
	}()
	created, err := ops.Created(stop)
	if err != nil {
		failure = raceFailure("stop-birth", err)
		return nil, row, failure
	}
	if created != row.Created {
		failure = stage("stop-birth", errors.New("process birth changed after classification"))
		return nil, row, failure
	}
	same, err := ops.SameObject(query, stop)
	if err != nil {
		failure = stage("stop-object", err)
		return nil, row, failure
	}
	if !same {
		failure = stage("stop-object", errors.New("process object changed after classification"))
		return nil, row, failure
	}
	if exited, err := ops.Exited(query); err != nil {
		failure = stage("wait-after-stop-rights", err)
		return nil, row, failure
	} else if exited {
		row.Stage = "exited-after-stop-rights"
		return nil, row, nil
	}
	row.Stage = "installed-stop-admitted"
	keep = true
	return &NativeUpgradeProcess{Handle: stop, Pid: candidate.PID, Image: row.Image, release: ops.Close}, row, nil
}

func AwaitUpgradeMetadata(ctx context.Context, query windows.Handle, ops UpgradeCensusOps, read func() error) (bool, error) {
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return false, errors.Join(lastErr, err)
		}
		err := read()
		if err == nil {
			return false, nil
		}
		lastErr = err
		exited, waitErr := ops.Exited(query)
		if waitErr != nil {
			return false, errors.Join(err, waitErr)
		}
		if exited {
			return true, nil
		}
		_, bounded := ctx.Deadline()
		if !bounded || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return false, err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, errors.Join(err, ctx.Err())
		case <-timer.C:
		}
	}
}
