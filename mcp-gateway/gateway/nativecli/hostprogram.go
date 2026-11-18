package nativecli

// The host-neutral program checks live in gateway/internal/hostprogram.

import (
	"context"
	"os"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/hostprogram"
)

type (
	Image              = hostprogram.Image
	nativeProductImage = hostprogram.Program
	cliInstallRoot     = hostprogram.InstallRoot
)

func AdoptImage(file *os.File, directory *programfiles.Hold, program, key string) *Image {
	return hostprogram.AdoptImage(file, directory, program, key)
}

func OpenSource(ctx context.Context, name string) (*os.File, error) {
	return hostprogram.OpenSource(ctx, name)
}

func OpenMovableSource(ctx context.Context, name string) (*os.File, error) {
	return hostprogram.OpenMovableSource(ctx, name)
}

func selectSavedImage(ctx context.Context, stored []string, hold func(context.Context, string) (nativeProductImage, error)) (nativeProductImage, error) {
	return hostprogram.SelectSaved(ctx, stored, hold)
}

func sameCLIInstall(root cliInstallRoot, a, b string, sameRoot func(string, string) bool) bool {
	return hostprogram.SameInstall(root, a, b, sameRoot)
}

func sameCLIInstallRoot(a, b string) bool { return hostprogram.SameRoot(a, b) }

func followingImage[I any](follow func(context.Context, string) (string, error), hold func(context.Context, string) (I, error)) func(context.Context, string) (I, error) {
	return hostprogram.Following(follow, hold)
}
