//go:build !windows

package main

import (
	"context"
	"os"
)

// removeHeldImage deletes the regular file at path when its image is image.
func removeHeldImage(ctx context.Context, path string, image agentUpdateImage) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	if !updateImageMatches(ctx, image, path) {
		return false, nil
	}
	return true, os.Remove(path)
}
