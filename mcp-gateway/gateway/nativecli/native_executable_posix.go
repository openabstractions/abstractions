//go:build darwin || linux

package nativecli

import (
	"io"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/hostprogram"
)

func NativeExecutable(reader io.ReaderAt, size int64) error {
	return hostprogram.NativeExecutable(reader, size)
}
