//go:build !windows

package main

import "context"

func listenRuntimeOpenCodeMessages(context.Context, runtimeFlags, *applicationsHost) (func() error, error) {
	return func() error { return nil }, nil
}
