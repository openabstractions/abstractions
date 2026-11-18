// Package setupio edits an agent host program's configuration files atomically, checking each
// file's identity before it writes. An integration's connection.update command uses it.
package setupio

import (
	"bytes"
	"context"
	"errors"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
)

type IdentityRef interface {
	FileID() fileid.FileID
	File() *os.File
	Close() error
}

func Open(ctx context.Context, path string, directory bool) (fileid.Handle, string, error) {
	h, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return fileid.Handle{}, "", err
	}
	stored, err := Describe(h, directory)
	if err != nil {
		h.Close()
		return fileid.Handle{}, "", err
	}
	return h, stored, nil
}

func Describe(h IdentityRef, directory bool) (string, error) {
	if h.FileID().IsDir() != directory {
		return "", errors.New("wrong file kind")
	}
	info, err := h.File().Stat()
	if err != nil || (!directory && !info.Mode().IsRegular()) {
		return "", errors.New("not an ordinary executable file")
	}
	stored, err := h.FileID().Stored()
	if err != nil {
		return "", err
	}
	return stored.String(), nil
}

func Current(ctx context.Context, handles []IdentityRef) bool {
	for _, h := range handles {
		if registered, ok := h.(interface{ Check(context.Context) error }); ok {
			if registered.Check(ctx) != nil {
				return false
			}
			continue
		}
		current, err := fileid.Resolve(ctx, fileid.Self, h.FileID().Path(), fileid.Options{Links: fileid.RefuseLinks})
		if err != nil || !current.Equal(h.FileID()) {
			return false
		}
	}
	return true
}

// CLIResult is a host program command's bounded output, diagnostic stream and exit code.
type CLIResult struct {
	Output, Diagnostic []byte
	Code               int
	NotStarted         bool
}

// Output is a command output buffer bounded at 32 KiB.
type Output struct{ bytes.Buffer }

func (b *Output) Write(p []byte) (int, error) {
	if len(p) > 32<<10-b.Len() {
		return 0, errors.New("vendor output bound")
	}
	return b.Buffer.Write(p)
}
