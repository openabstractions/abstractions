//go:build !windows

package main

import (
	"context"
	"io"
)

// The page after the installation is Windows Setup's; elsewhere the Panel's
// Apps page offers the same parts.
func runSetupChoices(context.Context, string, string, string, io.Writer) int { return 2 }

func runSetupAdd(context.Context, string, string) int { return 2 }

func runSetupChoicesShown(context.Context, string) int { return 2 }

func resumeSetupAdd(context.Context) {}
