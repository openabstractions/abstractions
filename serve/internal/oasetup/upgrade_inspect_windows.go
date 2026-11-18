package oasetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

func InspectUpgradeCensusContext(ctx context.Context, folders []string, ops UpgradeCensusOps, output io.Writer) error {
	encoder := json.NewEncoder(output)
	var writeErr error
	err := ReadOnlyUpgradeCensus(ctx, folders, ops, func(row UpgradeCensusObservation) {
		writeErr = errors.Join(writeErr, encoder.Encode(row))
	})
	return errors.Join(err, writeErr)
}

func ReadOnlyUpgradeCensus(ctx context.Context, folders []string, ops UpgradeCensusOps, observe func(UpgradeCensusObservation)) error {
	processes, err := CensusUpgradeProcessesContext(ctx, folders, ops, observe)
	for _, process := range processes {
		err = errors.Join(err, process.Close())
	}
	return err
}

func serviceInspectUpgrade(request ServiceRequest, output io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	folders, _, err := UpgradeFolders(request.Folder, nil)
	if err != nil {
		return fmt.Errorf("upgrade inspection stage=folders: %w", err)
	}
	path, err := ExclusionPath(request.Scope)
	if err != nil {
		return fmt.Errorf("upgrade inspection stage=storage-path: %w", err)
	}
	encoder := json.NewEncoder(output)
	sid, err := CurrentUserSID()
	if err != nil {
		return fmt.Errorf("upgrade inspection stage=caller-token: %w", err)
	}
	if err := encoder.Encode(map[string]any{
		"scope": request.Scope, "pid": os.Getpid(), "folders": folders,
		"caller_sid": sid, "elevated": windows.GetCurrentProcessToken().IsElevated(),
		"context": "current caller only; not SYSTEM proof", "exclusion_path": path,
		"storage_write_tested": false, "process_stop_requested": false,
	}); err != nil {
		return err
	}
	var failure error
	if info, err := os.Lstat(path); err == nil {
		failure = errors.Join(failure, encoder.Encode(map[string]any{"stage": "record-metadata", "present": true, "regular": info.Mode().IsRegular(), "readonly": info.Mode().Perm()&0200 == 0}))
	} else if errors.Is(err, os.ErrNotExist) {
		failure = errors.Join(failure, encoder.Encode(map[string]any{"stage": "record-metadata", "present": false}))
	} else {
		failure = errors.Join(failure, fmt.Errorf("upgrade inspection stage=record-metadata path=%q: %w", path, err))
	}
	if request.Scope == "machine" {
		for _, directory := range []string{filepath.Dir(filepath.Dir(path)), filepath.Dir(path)} {
			err := requireAdministrativeOwner(directory)
			row := map[string]any{"stage": "read-directory-owner", "path": directory}
			if err != nil {
				row["error"] = err.Error()
				failure = errors.Join(failure, fmt.Errorf("upgrade inspection stage=read-directory-owner path=%q: %w", directory, err))
			}
			failure = errors.Join(failure, encoder.Encode(row))
		}
	}
	return errors.Join(failure, InspectUpgradeCensusContext(ctx, folders, SystemUpgradeCensusOps(), output))
}
