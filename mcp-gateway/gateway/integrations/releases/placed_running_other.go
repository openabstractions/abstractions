//go:build !windows && !linux

package releases

import "context"

// placedCopyRunning: helper copies are placed on Windows only.
func placedCopyRunning(context.Context, string) (bool, error) { return false, nil }

// CopyExits finds no running process of path on this system.
func CopyExits(context.Context, string) (<-chan struct{}, bool, error) { return nil, false, nil }
