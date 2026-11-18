package setup

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// PruneMovedAgentImages deletes the helper copies an update moved aside in
// root. A copy a running app still holds open refuses deletion and stays for
// a later pass, and so does a copy keep names: the copies a retained update or
// its Undo needs. A "<x>.tmp.previous" copy also stays while "<x>.tmp" exists. It returns how many copies it removed and how many it kept.
func PruneMovedAgentImages(ctx context.Context, root string, keep func(string) bool) (removed, kept int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return removed, kept
		}
		path := filepath.Join(root, entry.Name())
		if !movedAgentImageName(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		if keep != nil && keep(path) || stagedCopyKept(path) {
			kept++
			continue
		}
		id, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
		if err == nil {
			err = deleteAgentImagePinned(ctx, path, id)
		}
		if err != nil {
			kept++
			continue
		}
		removed++
	}
	return removed, kept
}

// PruneInstalledMovedAgentImages runs PruneMovedAgentImages on the installed
// runtime's helper folder.
func PruneInstalledMovedAgentImages(ctx context.Context, keep func(string) bool) (removed, kept int) {
	home, err := CurrentHome()
	if err != nil || home.Isolated {
		return 0, 0
	}
	return PruneMovedAgentImages(ctx, filepath.Join(home.Config, "agent-integrations"), keep)
}

// movedAgentImageName reports a file name Setup gives a helper copy it moved
// aside: "<helper>.exe.<hex>.tmp.previous" or ".oa-helper-old-<digits>".
func movedAgentImageName(leaf string) bool {
	lower := strings.ToLower(leaf)
	if digits, ok := strings.CutPrefix(lower, ".oa-helper-old-"); ok {
		return digits != "" && len(digits) <= 20 && strings.Trim(digits, "0123456789") == ""
	}
	if !strings.HasSuffix(lower, ".previous") {
		return false
	}
	for strings.HasSuffix(lower, ".previous") {
		lower = strings.TrimSuffix(lower, ".previous")
	}
	stem, ok := strings.CutSuffix(lower, ".tmp")
	if !ok {
		return false
	}
	i := strings.LastIndex(stem, ".exe.")
	if i <= 0 {
		return false
	}
	digest := stem[i+len(".exe."):]
	return digest != "" && len(digest) <= 128 && strings.Trim(digest, "0123456789abcdef") == ""
}

// stagedCopyKept reports whether the staged copy "<x>.tmp" that path, a
// "<x>.tmp.previous" name, was moved aside for is still in its folder.
func stagedCopyKept(path string) bool {
	staged := path
	for strings.HasSuffix(strings.ToLower(staged), ".previous") {
		staged = staged[:len(staged)-len(".previous")]
	}
	if !strings.HasSuffix(strings.ToLower(staged), ".tmp") {
		return false
	}
	_, err := os.Lstat(staged)
	return !os.IsNotExist(err)
}
