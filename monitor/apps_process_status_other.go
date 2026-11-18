//go:build !windows

package main

import "context"

func observeAppsProcesses(context.Context, string, []string) (map[string]bool, error) {
	return nil, nil
}
