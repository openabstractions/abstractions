//go:build !windows

package plug

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// holdProgramFile opens program; outside Windows an open file does not keep
// others from replacing its name.
func holdProgramFile(program string) (*os.File, error) { return os.Open(program) }

// checksPublisher is false outside Windows, where the agent_host signer
// names a Windows publisher.
const checksPublisher = false

func heldPublisher(*os.File) (string, error) { return "", nil }

// heldPath is the held file's path with its links resolved.
func heldPath(_ context.Context, file *os.File) (string, error) {
	return filepath.EvalSymlinks(file.Name())
}

// endProgram ends p.
func endProgram(p *os.Process) error { return p.Kill() }

// startedFromHeld is nil outside Windows, where the start executes the
// held file's resolved path and the hold keeps no name.
func startedFromHeld(context.Context, *os.Process, *os.File) error { return nil }

// checkStartedFromHeld is startedFromHeld; tests replace it.
var checkStartedFromHeld = startedFromHeld

// startSuspended leaves cmd as it is outside Windows.
func startSuspended(*exec.Cmd) {}

// resumeStarted is nil outside Windows, where the program was not suspended.
func resumeStarted(*os.Process) error { return nil }
