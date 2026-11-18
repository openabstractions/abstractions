//go:build !windows

package agentconn

import "log"

// agentStartMemoryLimit is zero outside Windows: supervision holds no
// per-process memory limit there.
// A limit the person set is named in one log line and the start runs
// without it.
func agentStartMemoryLimit(memory uint64) uint64 {
	if memory != 0 {
		log.Printf("agent start: the startup setting Process memory limit (%d bytes) is not applied on this system; the start runs without it", memory)
	}
	return 0
}
