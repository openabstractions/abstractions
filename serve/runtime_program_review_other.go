//go:build !windows

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

import "context"

// Program Review captures a Windows shipped image by its retained native hold.
func captureProgramReviewImage(context.Context, string) (*oasetup.HeldApplicationManifest, string, error) {
	return nil, "", oasetup.ErrApplicationManifestUnsupported
}
