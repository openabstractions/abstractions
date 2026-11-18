//go:build !windows

package plug

import (
	"context"
	"os"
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
