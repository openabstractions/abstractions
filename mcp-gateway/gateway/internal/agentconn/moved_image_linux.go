package agentconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// heldStartName is the name that starts held, the file at path, whatever
// path names by then: the descriptor's own entry. A folder above held that
// another account may change, or one that does not read, refuses the start.
func heldStartName(held *os.File, path string) (string, error) {
	if err := privatedir.CheckHeldChain(held, path); err != nil {
		return "", fmt.Errorf("handover: the published connector's folders: %w", err)
	}
	return "/proc/self/fd/" + strconv.Itoa(int(held.Fd())), nil
}

// ownImagePath is the path Linux names this process's image by now. A
// package update exchanges the helper's folder, so the running image is
// named inside the staging folder, and once that folder is removed the
// kernel adds " (deleted)".
func ownImagePath() string {
	path, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return ""
	}
	return path
}

// agentChildImageKey is the file key of the image process pid runs, read
// from the kernel's own reference to it, which stays valid after its name is
// moved or removed. A test replaces it.
var agentChildImageKey = func(_ context.Context, pid int) (string, error) {
	image, err := os.Open("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return "", err
	}
	defer image.Close()
	return fileid.FileKeyOf(image)
}

// startAgentSuccessor starts cmd on two pipes and keeps it only when
// verified confirms its image. Verification runs before the child is reaped,
// so its PID cannot name another process.
func startAgentSuccessor(cmd *exec.Cmd, verified func(int) bool) (*handover.Successor, error) {
	childIn, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	out, childOut, err := os.Pipe()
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
			select {
			case <-exited:
				return
			default:
			}
			// The reaper has not run, so the PID still names the child.
			if err := cmd.Process.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
				//unchecked: fixed diagnostics go to the helper's stderr
				fmt.Fprintf(os.Stderr, "handover: successor stop failed: %v\n", err)
			}
		},
	}
	kept := verified(cmd.Process.Pid)
	go func() {
		err := cmd.Wait()
		close(exited)
		if err != nil && cmd.ProcessState == nil {
			//unchecked: fixed diagnostics go to the helper's stderr
			fmt.Fprintf(os.Stderr, "handover: successor exit unconfirmed: %v\n", err)
		}
		close(retired)
	}()
	if !kept {
		successor.Close()
		return nil, &handover.RejectedSuccessor{Retired: retired}
	}
	return successor, nil
}
