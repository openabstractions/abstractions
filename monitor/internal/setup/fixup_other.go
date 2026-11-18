//go:build !windows

package setup

import (
	"context"
	"errors"

	watch "github.com/openabstractions/abstraction-watch/go"
)

// Fix-ups repair a Windows Installer package; elsewhere none is installed.
func installedPackage(string) (bool, error) { return false, nil }

func repairPackage(context.Context, string) error {
	return errors.New("repair needs Windows Installer")
}

func folderProgramRunning(string) (bool, error) { return false, nil }

func folderProcesses([]string) ([]uint32, error) { return nil, nil }

func observeFolderExits(context.Context, []string, func(*watch.ExitSource)) ([]uint32, bool, error) {
	return nil, true, nil
}
