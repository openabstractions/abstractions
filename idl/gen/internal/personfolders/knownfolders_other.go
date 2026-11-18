//go:build !windows

package personfolders

// lookUpKnownFolders has nothing to ask outside Windows: every per-user
// folder follows the environment on each lookup.
func lookUpKnownFolders() error { return nil }
