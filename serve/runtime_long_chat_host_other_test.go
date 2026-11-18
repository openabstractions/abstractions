//go:build !windows

package main

import (
	"os"
	"os/exec"
	"testing"
)

// longChatNode is Node itself where the proof has no single-executable
// build; the runtime keeps a script host's chats inline.
func longChatNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("the long-chat proof runs the OpenCode provider under Node, and node is not on PATH: %v", err)
	}
	return node
}

func longChatCommand(t *testing.T, cmd func(name string, args ...string) *exec.Cmd, file, pattern string) *exec.Cmd {
	c := cmd(longChatNode(t), "--expose-gc", "--test", "--test-name-pattern", pattern, file)
	c.Env = os.Environ()
	return c
}
