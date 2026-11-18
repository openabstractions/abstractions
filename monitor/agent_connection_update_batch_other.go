//go:build !windows

package main

import (
	"context"
)

func runAgentConnectionUpdateBatch(context.Context) error { return nil }
