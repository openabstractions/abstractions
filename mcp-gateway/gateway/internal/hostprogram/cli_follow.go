package hostprogram

import "github.com/openabstractions/abstraction-identity/fileid"

// A vendor that updates its agent CLI in place moves it to a new version
// folder of its own installation and removes the old one. Each vendor layout
// names the installation root of a path, or reports that the path is outside it.
type InstallRoot func(program string) (string, bool)

// SameInstall reports whether two locators are one path or two versions
// in one installation of the layout. It grants no execution authority.
func SameInstall(root InstallRoot, a, b string, sameRoot func(string, string) bool) bool {
	if a == b {
		return true
	}
	rootA, okA := root(a)
	rootB, okB := root(b)
	return okA && okB && sameRoot(rootA, rootB)
}

func SameRoot(a, b string) bool {
	same, err := fileid.SameFile(a, b)
	return err == nil && same
}
