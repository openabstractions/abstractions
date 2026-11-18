package oasetup

import (
	"context"

	"os"
)

// PackageImage is a held program inside an installed package, with its
// package folder and every folder down to it held.
type PackageImage interface {
	Program() string
	FileKey() string
	File() *os.File
	Check(context.Context) error
	Close() error
}
