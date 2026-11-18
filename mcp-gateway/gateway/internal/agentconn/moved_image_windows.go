package agentconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"golang.org/x/sys/windows"
)

// heldStartName is the name that starts held, the file at path: path
// itself, which the hold keeps from being replaced.
func heldStartName(_ *os.File, path string) (string, error) { return path, nil }

// ownImagePath is the path Windows names this process by now: after Setup
// moves the running image aside, the moved file.
func ownImagePath() string {
	return processImagePath(windows.CurrentProcess())
}

func processImagePath(process windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(process, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// agentChildImageKey is the file key of a started process's image; a test
// replaces it.
var agentChildImageKey = func(ctx context.Context, pid int) (string, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(process)
	path := processImagePath(process)
	if path == "" {
		return "", errors.New("handover: successor image unknown")
	}
	id, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return "", err
	}
	return id.Key(), nil
}

// startAgentSuccessor starts cmd and keeps it only when verified confirms
// its image.
func startAgentSuccessor(cmd *exec.Cmd, verified func(int) bool) (*handover.Successor, error) {
	return startWindowsAgentSuccessor(cmd, (*os.Process).Kill, verified)
}

func startWindowsAgentSuccessor(cmd *exec.Cmd, terminate func(*os.Process) error, verified func(int) bool) (*handover.Successor, error) {
	in, childIn, err := agentSuccessorPipe(false)
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	out, childOut, err := agentSuccessorPipe(true)
	if err != nil {
		return nil, errors.Join(err, in.Close())
	}
	defer childOut.Close()
	cmd.Stdin, cmd.Stdout = childIn, childOut
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, in.Close(), out.Close())
	}
	exited := make(chan struct{})
	retired := make(chan struct{})
	successor := &handover.Successor{
		In: in, Out: out, Exited: exited, Retired: retired,
		ReplayDeadline: func(deadline time.Time) error {
			return errors.Join(in.SetWriteDeadline(deadline), out.SetReadDeadline(deadline))
		},
		Stop: func() {
			// The exact child may still be alive when the pipes have
			// already returned. The old route never waits for this stop.
			select {
			case <-exited:
				return
			default:
			}
			go func() {
				if err := stopWindowsAgentSuccessor(cmd.Process, exited, terminate); err != nil {
					//unchecked: fixed diagnostics go to the helper's stderr
					fmt.Fprintf(os.Stderr, "handover: successor stop failed: %v\n", err)
				}
			}()
		},
	}
	// Hold the started process object through the existing image proof.
	// Its PID cannot be reused by an early exit and concurrent Wait.
	kept := verified(cmd.Process.Pid)
	go reapWindowsAgentSuccessor(cmd, exited, retired)
	if !kept {
		successor.Close()
		return nil, &handover.RejectedSuccessor{Retired: retired}
	}
	return successor, nil
}

func stopWindowsAgentSuccessor(process *os.Process, exited <-chan struct{}, terminate func(*os.Process) error) error {
	if windowsAgentSuccessorExited(process, exited) {
		return nil
	}
	err := terminate(process)
	if err != nil && windowsAgentSuccessorExited(process, exited) {
		return nil
	}
	return err
}

func windowsAgentSuccessorExited(process *os.Process, exited <-chan struct{}) bool {
	select {
	case <-exited:
		return true
	default:
	}
	var ended bool
	_ = process.WithHandle(func(handle uintptr) {
		result, err := windows.WaitForSingleObject(windows.Handle(handle), 0)
		ended = err == nil && result == windows.WAIT_OBJECT_0
	})
	select {
	case <-exited:
		return true
	default:
		return ended
	}
}

func reapWindowsAgentSuccessor(cmd *exec.Cmd, exited, retired chan<- struct{}) {
	// The independently owned process wait uses the original process object.
	// It does not depend on either stdio file or a later PID observation.
	var ended bool
	handleErr := cmd.Process.WithHandle(func(handle uintptr) {
		result, err := windows.WaitForSingleObject(windows.Handle(handle), windows.INFINITE)
		ended = err == nil && result == windows.WAIT_OBJECT_0
	})
	if ended {
		// Publish the exact signal before Wait releases the process handle.
		close(exited)
	}
	waitErr := cmd.Wait()
	if ended || cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		if !ended {
			close(exited)
		}
		close(retired)
		return
	}
	//unchecked: fixed diagnostics go to the helper's stderr
	fmt.Fprintf(os.Stderr, "handover: successor exit unconfirmed: %v\n", errors.Join(handleErr, waitErr))
}
