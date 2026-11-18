//go:build !windows

package main

import "os"

// renameAgentImageNoReplace moves from onto to and refuses an existing to.
func renameAgentImageNoReplace(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}
