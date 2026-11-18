package oasetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
)

type joinedUpgrade struct {
	Version   int             `json:"version"`
	Scope     string          `json:"scope"`
	Record    string          `json:"record"`
	Installer ProcessIdentity `json:"installer"`
}

func JoinedUpgradePath(path string) string { return filepath.Join(filepath.Dir(path), "joined.json") }

// Begin verifies the Burn token under the scope lock before admitting its MSI
// occurrence. End and rollback use the occurrence of their own MSI parent.
func (e ExclusionEnv) StoreJoinedUpgrade(ctx context.Context, path string, record *UpgradeExclusion, holder ProcessIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(joinedUpgrade{Version: 1, Scope: record.Scope, Record: UpgradeAsideName(record), Installer: holder})
	if err != nil {
		return err
	}
	return e.WriteUpgradeSidecar(JoinedUpgradePath(path), record.Scope, data)
}

func (e ExclusionEnv) WriteUpgradeSidecar(path, scope string, data []byte) error {
	if e.WriteContext != nil {
		// The scope lock orders writers. The native writer syncs and renames
		// in one attempt without the v1 exclusion-schema collision retry.
		return e.WriteContext(context.Background(), path, scope, data)
	}
	return e.Write(path, scope, data)
}

func (e ExclusionEnv) AdmittedUpgradeInstaller(path string, record *UpgradeExclusion) (ProcessIdentity, error) {
	path = JoinedUpgradePath(path)
	data, err := e.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return record.Installer, nil
	}
	if err != nil {
		return ProcessIdentity{}, err
	}
	if len(data) > ExclusionMaxBytes {
		return ProcessIdentity{}, errors.New("joined upgrade admission is too large")
	}
	if err := e.Trusted(path, record.Scope); err != nil {
		return ProcessIdentity{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var joined joinedUpgrade
	if err := decoder.Decode(&joined); err != nil {
		return ProcessIdentity{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ProcessIdentity{}, errors.New("joined upgrade admission has trailing data")
	}
	if joined.Version != 1 || joined.Scope != record.Scope || joined.Installer.PID == 0 || joined.Installer.Created < 0 {
		return ProcessIdentity{}, errors.New("invalid joined upgrade admission")
	}
	if joined.Record != UpgradeAsideName(record) {
		return record.Installer, nil
	}
	return joined.Installer, nil
}

// Burn can run its fallback rollback after the admitted MSI has exited.
// The caller, the joined MSI and the exclusion are checked under the scope lock.
func (e ExclusionEnv) canRollbackJoinedUpgrade(record *UpgradeExclusion, admitted, caller ProcessIdentity, rollback bool) bool {
	return rollback && record.Scope == "machine" && caller.Created > 0 && admitted.Created > 0 &&
		SameUpgradeInstaller(record.Installer, caller) && !SameUpgradeInstaller(record.Installer, admitted) &&
		e.Ended != nil && e.Ended(admitted)
}
