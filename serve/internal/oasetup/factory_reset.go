package oasetup

import (
	"context"

	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

type ResetRoots struct{ Local, Roaming string }

func ResetGuard(ctx context.Context, r ResetRoots, shared bool) (func(), error) {
	path := filepath.Join(r.Local, ".openabstractions-settings-lifecycle")
	for _, p := range []string{path, path + ".lock"} {
		if err := ResetSafePath(ctx, p); err != nil {
			return nil, err
		}
	}
	return cas.LockContext(ctx, path, shared)
}

// Existing fileid owns refusal of junctions and symlinks in every component.
// Missing targets still require a safe nearest existing parent.
func ResetSafePath(ctx context.Context, path string) error {
	return layout.CheckLocalStatePath(ctx, path)
}
