//go:build !windows

package main

import "context"

func readInstalledProviderPredecessor(context.Context) (*predecessorProviderRoster, error) {
	return nil, nil
}
