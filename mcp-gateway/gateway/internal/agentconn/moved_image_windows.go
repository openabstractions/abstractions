package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"golang.org/x/sys/windows"
)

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

// ownImageMoved reports whether Setup moved this process's image aside.
func ownImageMoved() bool {
	_, moved := nativecli.MovedAgentImage(ownImagePath())
	return moved
}

// routeMovedImageCall serves one tool call of the helper whose stdio ctx
// carries. While this process's image is current the local server answers.
// Once Setup has moved it aside, the call waits by its own deadline for the
// handover and the successor answers it (agentStdio.serveMoved). A picture or
// video whose job read was refused because the image moved during the call is
// followed again by the successor. Only a handover that cannot succeed names
// the restart.
func routeMovedImageCall(ctx context.Context, request mcp.Request, local func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	stdio := agentStdioFrom(ctx)
	moved := ownImageMoved
	var params json.RawMessage
	if stdio != nil {
		moved = stdio.ImageMoved
		params, _ = json.Marshal(request.GetParams())
	}
	if !moved() {
		release := func() {}
		if stdio != nil {
			// A switch meanwhile keeps a Send that runs here uncertain.
			release = stdio.SendRunsLocally(params)
		}
		result, err := local(ctx)
		release()
		if stdio != nil && err == nil && moved() {
			if resume := handover.PictureResume(request, result); resume != nil {
				if answer, served := stdio.ServeMoved(ctx, resume); served {
					return answer, nil
				}
			}
		}
		return result, err
	}
	if stdio != nil {
		if answer, served := stdio.ServeMoved(ctx, params); served {
			return answer, nil
		}
		if parked, _ := stdio.Parked(); parked {
			return movedImageAnswer(handover.ParkedSentence), nil
		}
	}
	title, _ := nativecli.MovedAgentImage(ownImagePath())
	return movedImageAnswer(nativecli.MovedAgentImageSentence(title)), nil
}

// agentImageSigned reports a signed build: this process's moved image
// carries a trusted embedded signer. A test replaces it.
var agentImageSigned = func(program string) bool { return installed.Signed(program) }

// agentSuccessorAuthentic decides, on a signed build, whether the held
// candidate is signed by the same publisher key as reference, this process's
// moved image. A test replaces it.
var agentSuccessorAuthentic = func(program, reference string) bool { return installed.SameSignerAs(program, reference) }

// agentSuccessorBeforeStart runs after the candidate is verified and held,
// before it starts; a test tries to replace the file there.
var agentSuccessorBeforeStart = func(string) {}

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

// agentSuccessorLauncher starts the published connector at program, the path
// this process started from, with the arguments and environment this process
// started with, in folder. The candidate is opened with links refused and
// held without write or delete sharing from its verification until the
// started process is confirmed to run that same file; nothing reaches it
// before. It returns nil when program is not a connector.
func agentSuccessorLauncher(program, folder string, args, env []string, read agentEnrollmentRead) func(context.Context) (*handover.Successor, error) {
	application := dedicatedAgentApplication(program)
	if application == "" || folder == "" || read == nil {
		return nil
	}
	args, env = append([]string(nil), args...), append([]string(nil), env...)
	return func(ctx context.Context) (*handover.Successor, error) {
		moved := ownImagePath()
		if moved == "" || identity.SamePathName(filepath.Clean(moved), filepath.Clean(program)) {
			return nil, fmt.Errorf("%w: this process still runs the published connector", handover.ErrHandoverRefused)
		}
		held, err := nativecli.OpenSource(ctx, program)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, handover.ErrPublicationPending
			}
			return nil, err
		}
		defer held.Close()
		key, err := fileid.FileKeyOf(held)
		if err != nil {
			return nil, err
		}
		candidate := held.Name()
		if info, err := held.Stat(); err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("handover: no published connector")
		}
		// The runtime's kept image is the authority (CONNECTOR-HANDOVER-AUTH,
		// ruling c): it reads enrolled only while the file at the enrolled
		// path carries the key it recorded at Keep or at the update's commit.
		if err := agentEnrollmentHolds(ctx, read, application, candidate); err != nil {
			return nil, err
		}
		if RefusesSuccessor(candidate, moved) {
			return nil, fmt.Errorf("%w: the published connector %s is not signed by this connector's publisher", handover.ErrHandoverRefused, candidate)
		}
		agentSuccessorBeforeStart(candidate)
		// The helper has no console of its own; its successor opens none.
		cmd := childproc.Hidden(exec.Command(candidate, args...))
		cmd.Dir = folder
		cmd.Env = env
		cmd.Stderr = os.Stderr
		return startWindowsAgentSuccessor(cmd, (*os.Process).Kill, func(pid int) bool {
			started, err := agentChildImageKey(ctx, pid)
			return err == nil && started == key
		})
	}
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

// RefusesSuccessor reports a published connector that may not succeed this
// process's moved image: on a signed build, one the moved image's publisher
// did not sign.
func RefusesSuccessor(candidate, moved string) bool {
	return agentImageSigned(moved) && !agentSuccessorAuthentic(candidate, moved)
}
