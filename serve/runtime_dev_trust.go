package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// devTrustFolder is the machine's development trust list folder.
var devTrustFolder = identity.DevTrustFolder

// followDevTrust tells identity of every change to the development trust
// list folder, so an added or removed key decides at the next decision.
// Until the folder exists it watches the nearest folder above it for the
// folder's arrival. The watch keeps start's values and outlives its
// cancellation. With no start or no folder nothing is watched, and identity
// reads the list at every use. It returns the function that stops it.
func followDevTrust(start context.Context) func() {
	folder := devTrustFolder()
	if folder == "" || start == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(start))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			watched := nearestFolder(folder)
			source, err := watch.NewDirSource([]string{watched}, nil, 0)
			if err != nil {
				slog.Warn("identity: the dev trust list folder is not watched; the list is read at every decision", "folder", watched, "error", err)
				identity.SetDevTrustWatched(false)
				return
			}
			// A change before the watch was armed reads now.
			identity.SetDevTrustWatched(true)
			rearm := awaitDevTrust(ctx, source, watched, folder)
			_ = source.Close()
			if !rearm {
				if ctx.Err() == nil {
					slog.Warn("identity: the dev trust list watch ended; the list is read at every decision", "folder", watched, "error", source.Err())
				}
				identity.SetDevTrustWatched(false)
				return
			}
		}
	}()
	return func() { cancel(); <-done }
}

// awaitDevTrust reports each settled change of watched to identity. It
// reports true when the folder to watch changed: the list folder appeared
// below a watched ancestor, or the watched folder went.
func awaitDevTrust(ctx context.Context, source *watch.DirSource, watched, folder string) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-source.Changes():
			if !open {
				identity.DevTrustChanged()
				return errors.Is(source.Err(), watch.ErrRootGone)
			}
			identity.DevTrustChanged()
			if watched != folder && nearestFolder(folder) != watched {
				return true
			}
		}
	}
}

// nearestFolder is folder, or its nearest ancestor that exists.
func nearestFolder(folder string) string {
	for {
		if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
			return folder
		}
		parent := filepath.Dir(folder)
		if parent == folder {
			return folder
		}
		folder = parent
	}
}
