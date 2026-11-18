// Package knownfolders pins a test process's Windows known folders under the
// stand-in person that personfolders.Main made.
package knownfolders

// Pinned wraps a test run so its known-folder lookups happen first, after
// personfolders.Main entered the stand-in and before any test runs:
// os.Exit(personfolders.Main(knownfolders.Pinned(m))).
func Pinned(m interface{ Run() int }) interface{ Run() int } { return pinned{m} }

type pinned struct{ m interface{ Run() int } }

func (p pinned) Run() int {
	pinKnownFolders()
	return p.m.Run()
}
