//go:build windows || linux

package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// startImagePath is the path this process started from.
var startImagePath = ownImagePath()

// ownImageMoved reports whether this process's image has moved from the path
// it started from: Setup moves it aside on Windows, and a package update
// exchanges its folder on Linux.
func ownImageMoved() bool {
	now := ownImagePath()
	return startImagePath != "" && now != "" && !identity.SamePathName(filepath.Clean(now), filepath.Clean(startImagePath))
}

// ownImageKey is the file key of the image this process runs.
func ownImageKey(ctx context.Context) (string, error) { return agentChildImageKey(ctx, os.Getpid()) }

// startImageTitle names the app whose helper this process started as.
func startImageTitle() string {
	e, _ := integrations.ForHelperFile(filepath.Base(startImagePath), runtime.GOOS)
	return e.Title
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
		if stdio.plug {
			// A plug's call waits for the hand-over by its own wait.
			_, until := agentAdmissionUntil(ctx)
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, until)
			defer cancel()
		}
		if answer, served := stdio.ServeMoved(ctx, params); served {
			return answer, nil
		}
		if retryParkedAdmissions(ctx, stdio) {
			if answer, served := stdio.ServeMoved(ctx, params); served {
				return answer, nil
			}
		}
		if parked, _ := stdio.Parked(); parked {
			return movedImageAnswer(handover.ParkedSentence), nil
		}
	}
	if stdio != nil && stdio.plug {
		return movedImageAnswer(handover.MovingSentence), nil
	}
	return movedImageAnswer(nativecli.MovedAgentImageSentence(startImageTitle())), nil
}

// retryParkedAdmissions asks the presence owner of each parked admission of
// stdio to admit again now, as a tool call on a parked chat does, and waits
// by the call's admission wait for the relay to leave its park. It reports
// whether the relay is no longer parked.
func retryParkedAdmissions(ctx context.Context, stdio *agentStdio) bool {
	parked, change := stdio.Parked()
	if !parked {
		return false
	}
	ctx, until := agentAdmissionUntil(ctx)
	admitted := false
	for _, held := range stdio.ParkedAdmissions() {
		if admission, ok := held.(*agentToolAdmission); ok && admission.AwaitRetry(ctx, until) {
			admitted = true
		}
	}
	if !admitted {
		return false
	}
	expired, stop := chatpresence.TimerAt(until)
	defer stop()
	for parked {
		select {
		case <-change:
		case <-expired:
			return false
		case <-ctx.Done():
			return false
		}
		parked, change = stdio.Parked()
	}
	return true
}

// agentSuccessorBeforeStart runs after the candidate is verified and held,
// before it starts; a test tries to replace the file there.
var agentSuccessorBeforeStart = func(string) {}

// agentSuccessorLauncher starts the published connector at program, the path
// this process started from, with the arguments and environment this process
// started with, in folder. The candidate is opened with links refused and
// held without write or delete sharing until the started process is
// confirmed to run that same file; nothing reaches it before. The runtime
// identifies the started process when it connects and decides its standing.
// It returns nil when program is not a connector.
func agentSuccessorLauncher(program, folder string, args, env []string) func(context.Context) (*handover.Successor, error) {
	if dedicatedAgentApplication(program) == "" {
		return nil
	}
	return successorLauncher(program, folder, args, env)
}

// plugSuccessorLauncher starts the file now at program, the path this plug
// started from, as agentSuccessorLauncher does. The plug's registered
// application keys the hand-over, so any file name serves. The runtime
// admits the started process as it admits any start of that program.
func plugSuccessorLauncher(program, folder string, args, env []string) func(context.Context) (*handover.Successor, error) {
	if !filepath.IsAbs(program) {
		return nil
	}
	return successorLauncher(program, folder, args, env)
}

func successorLauncher(program, folder string, args, env []string) func(context.Context) (*handover.Successor, error) {
	if folder == "" {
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
		start, err := heldStartName(held, candidate)
		if err != nil {
			return nil, err
		}
		agentSuccessorBeforeStart(candidate)
		// The helper has no console of its own; its successor opens none.
		cmd := childproc.Hidden(exec.Command(start, args...))
		cmd.Args[0] = candidate
		cmd.Dir = folder
		cmd.Env = env
		cmd.Stderr = os.Stderr
		return startAgentSuccessor(cmd, func(pid int) bool {
			started, err := agentChildImageKey(ctx, pid)
			return err == nil && started == key
		})
	}
}
