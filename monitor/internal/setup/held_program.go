package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// HeldProgram is an installed program Setup holds open while it re-pins the
// app's entry to it: no process can write the file until Close, and its
// bytes were checked against the package's receipt through this handle.
type HeldProgram struct {
	Path   string
	SHA256 string
	file   *os.File
}

// Close releases the program.
func (h HeldProgram) Close() error {
	if h.file == nil {
		return nil
	}
	return h.file.Close()
}

// holdPinnedProgram opens pin's file excluding writers and checks its size
// and SHA-256 through that handle.
func holdPinnedProgram(ctx context.Context, pin sevenZipPin) (HeldProgram, error) {
	file, err := openWriteExcluded(pin.Path)
	if err != nil {
		return HeldProgram{}, err
	}
	held := HeldProgram{Path: pin.Path, SHA256: strings.ToLower(pin.SHA256), file: file}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("the installed program is not a regular file")
	}
	if err == nil && info.Size() != pin.Bytes {
		err = errPinnedSize
	}
	if err == nil {
		sum := sha256.New()
		var total int64
		if err = copyBounded(ctx, sum, file, make([]byte, archiveChunk), &total, pin.Bytes); err == nil && !strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), pin.SHA256) {
			err = errPinnedDigest
		}
	}
	if err != nil {
		return HeldProgram{}, errors.Join(fmt.Errorf("the installed program does not match its package: %w", err), held.Close())
	}
	return held, nil
}
