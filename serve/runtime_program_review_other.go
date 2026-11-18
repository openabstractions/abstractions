//go:build !windows

package main

import "context"

// Program Review captures a Windows shipped image by its retained native hold.
func captureProgramReviewImage(context.Context, string) (*heldApplicationManifest, string, error) {
	return nil, "", errApplicationManifestUnsupported
}
