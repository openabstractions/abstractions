//go:build !windows

package main

import (
	"context"

	identity "github.com/openabstractions/abstraction-identity"
)

func duplicateApplicationEngineJob(*identity.Peer, string, int64) (applicationEngineJob, error) {
	return nil, identity.ErrUnimplemented
}

func engineProcessOf(*identity.Peer, string) (identity.Process, error) {
	return identity.Process{}, identity.ErrUnimplemented
}

func pinEngineDescent(context.Context, *identity.Peer, string, string) (func() error, func(), error) {
	return nil, nil, identity.ErrUnimplemented
}
