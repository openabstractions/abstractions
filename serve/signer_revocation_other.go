//go:build !windows

package main

import "context"

// fetchSignerRevocation has no signature revocation to read here.
func fetchSignerRevocation(context.Context, string, string) (revocationAnswer, error) {
	return revocationAnswer{}, nil
}
