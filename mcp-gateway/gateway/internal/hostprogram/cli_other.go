//go:build !darwin && !linux

package hostprogram

import (
	"context"
	"errors"
	"io"
	"regexp"
)

// Native command selection by PATH is a macOS and Linux rule. Here each call
// answers that it is unavailable.

var errNativeSelection = errors.New("native command selection is unavailable on this system")

// NativeCLI is the held native program of one vendor CLI and its version.
type NativeCLI struct{}

func (*NativeCLI) Program() string                            { return "" }
func (*NativeCLI) FileKey() string                            { return "" }
func (*NativeCLI) Version() string                            { return "" }
func (*NativeCLI) CheckProduct(context.Context, string) error { return errNativeSelection }
func (*NativeCLI) Release() error                             { return nil }

// ErrScript marks a command that is a script, such as an npm install.
var ErrScript = errors.New("the command is a script, not a native program")

func HoldNative(context.Context, string) (Program, error) { return nil, errNativeSelection }

func Candidates(string, string, string) []string { return nil }

func SelectNative(context.Context, string, string, []string, *regexp.Regexp, func(context.Context, string) ([]byte, error)) (*NativeCLI, error) {
	return nil, errNativeSelection
}

func CheckVersion(context.Context, *NativeCLI, string, *regexp.Regexp, func(context.Context, string) ([]byte, error)) error {
	return errNativeSelection
}

func HoldSaved(context.Context, []string, func(context.Context, string) (string, error)) (*NativeCLI, error) {
	return nil, errNativeSelection
}

func NativeExecutable(io.ReaderAt, int64) error { return errNativeSelection }
