//go:build !windows

package agentconn

// launcherHeld has no launcher handle to hold here yet, so answering stays
// unlisted and refused (RULING-2026-11-28-asks-answering-over-mcp).
func launcherHeld() bool { return false }
