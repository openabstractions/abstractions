package plug

import (
	"context"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// localAppData is the account's local application data folder.
func localAppData() (string, error) { return layout.LocalAppData() }

// bundleFolder finds no bundle on Windows.
func bundleFolder(context.Context, string) (string, bool) { return "", false }
