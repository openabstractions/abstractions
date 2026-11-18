package agentconn

import "path/filepath"

// recordProgram is the program file the helper record opens: this program's
// path with links resolved once. macOS reports the path the program was
// started by, which may run through a link (/opt/homebrew/bin, a linked
// home folder), and the record refuses a link on the path it opens.
func recordProgram(program string) string {
	if resolved, err := filepath.EvalSymlinks(program); err == nil {
		return resolved
	}
	return program
}
