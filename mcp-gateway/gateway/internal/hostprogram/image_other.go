//go:build !windows && !darwin && !linux

package hostprogram

import (
	"context"
	"errors"
	"os"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
)

type Image struct{}

func (*Image) Program() string { return "" }
func (*Image) FileKey() string { return "" }
func (*Image) Check(context.Context) error {
	return errors.New("native agent integration images are unavailable on this platform")
}
func (*Image) Close() error { return nil }

// AdoptImage holds nothing here: no file hold exists on this system.
func AdoptImage(*os.File, *programfiles.Hold, string, string) *Image { return &Image{} }
