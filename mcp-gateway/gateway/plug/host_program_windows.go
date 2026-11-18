package plug

import "github.com/openabstractions/abstraction-storage/go/layout"

// localAppData is the account's local application data folder.
func localAppData() (string, error) { return layout.LocalAppData() }
