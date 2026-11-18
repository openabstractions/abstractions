//go:build !windows

package knownfolders

// pinKnownFolders has nothing to pin where per-user folders come only from
// the environment.
func pinKnownFolders() {}
