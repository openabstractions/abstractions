//go:build !windows && !darwin && !linux

package nativecli

import (
	"context"
	"errors"
)

type CodexCLI struct{ *Image }

func (c *CodexCLI) Close() error {
	if c == nil || c.Image == nil {
		return nil
	}
	return c.Image.Close()
}

func (*CodexCLI) Version() string { return "" }
func SelectCodexCLI(context.Context, func(context.Context, string) ([]byte, error)) (*CodexCLI, error) {
	return nil, errors.New("native Codex CLI selection is unavailable on this platform")
}
