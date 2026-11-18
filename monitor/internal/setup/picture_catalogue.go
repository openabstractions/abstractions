package setup

import (
	"context"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// pictureCatalogue is the picture store's catalogue, its files by path.
type pictureCatalogue struct {
	files  map[string]storeconfig.PinnedFile
	models []storeconfig.PinnedModel
}

func newPictureCatalogue(files []storeconfig.PinnedFile, models []storeconfig.PinnedModel) pictureCatalogue {
	c := pictureCatalogue{models: models}
	if len(files) > 0 {
		c.files = make(map[string]storeconfig.PinnedFile, len(files))
		for _, f := range files {
			c.files[f.Path] = f
		}
	}
	return c
}

// complete is the catalogue's models every file of which size reports at its
// pinned size, in catalogue order. size answers a path's current size, false
// when no regular file is there.
func (c pictureCatalogue) complete(size func(path string) (int64, bool)) []string {
	var out []string
	for _, m := range c.models {
		whole := len(m.Files) > 0
		for _, path := range m.Files {
			n, ok := size(path)
			f, pinned := c.files[path]
			whole = whole && ok && pinned && n > 0 && f.Size == n
		}
		if whole {
			out = append(out, m.Name)
		}
	}
	return out
}

// completeAt is complete over the regular files beneath root.
func (c pictureCatalogue) completeAt(root string) []string {
	if len(c.models) == 0 {
		return nil
	}
	dir, err := fileid.Open(context.Background(), fileid.Self, root, fileid.Options{})
	if err != nil {
		return nil
	}
	defer dir.Close()
	return c.complete(func(path string) (int64, bool) {
		file, err := dir.Beneath(path, fileid.Options{})
		if err != nil {
			return 0, false
		}
		defer file.Close()
		info, err := file.File().Stat()
		if err != nil || !info.Mode().IsRegular() {
			return 0, false
		}
		return info.Size(), true
	})
}
