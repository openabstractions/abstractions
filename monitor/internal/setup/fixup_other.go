//go:build !windows

package setup

import (
	"context"

	watch "github.com/openabstractions/abstraction-watch/go"
)

// Windows Installer packages exist only on Windows.
func installedPackage(string) (bool, error) { return false, nil }

func folderProgramRunning(string) (bool, error) { return false, nil }

func folderProcesses([]string) ([]uint32, error) { return nil, nil }

func observeFolderExits(context.Context, []string, func(*watch.ExitSource)) ([]uint32, bool, error) {
	return nil, true, nil
}
