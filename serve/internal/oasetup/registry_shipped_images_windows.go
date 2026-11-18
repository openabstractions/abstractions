//go:build windows

package oasetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"io"
)

// RegistryHeldImageSHA256 never reopens a locator. Callers retain this image
// through their conditional effect, and recheck the same hold at that boundary.
func RegistryHeldImageSHA256(ctx context.Context, held *HeldApplicationManifest) (string, error) {
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(held.File, 0, int64(uint64(held.Stamp.FileSizeHigh)<<32|uint64(held.Stamp.FileSizeLow)))); err != nil {
		return "", err
	}
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
