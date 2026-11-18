//go:build !windows

package hostprogram

import (
	"context"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// Portable DATA checks do not establish a native executable hold.
func OpenSource(ctx context.Context, name string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := identity.LocalPathContext(ctx, name); err != nil {
		return nil, err
	}
	return os.Open(name)
}

// OpenMovableSource is OpenSource; outside Windows a descriptor prevents no
// rename.
func OpenMovableSource(ctx context.Context, name string) (*os.File, error) {
	return OpenSource(ctx, name)
}
