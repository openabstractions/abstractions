package nativecli

// The host-neutral program checks live in gateway/internal/hostprogram.

import (
	"context"
	"os"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/hostprogram"
)

type Image = hostprogram.Image

func AdoptImage(file *os.File, directory *programfiles.Hold, program, key string) *Image {
	return hostprogram.AdoptImage(file, directory, program, key)
}

func OpenSource(ctx context.Context, name string) (*os.File, error) {
	return hostprogram.OpenSource(ctx, name)
}

func OpenMovableSource(ctx context.Context, name string) (*os.File, error) {
	return hostprogram.OpenMovableSource(ctx, name)
}
