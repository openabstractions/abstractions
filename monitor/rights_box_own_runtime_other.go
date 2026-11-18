//go:build !windows

package main

import (
	"context"

	"github.com/openabstractions/abstraction-identity/listen"
)

func pinBoxOwnRightsProcess(context.Context, listen.FrameClient) (listen.FrameClient, error) {
	return listen.FrameClient{}, listen.ErrServerUntrusted
}
