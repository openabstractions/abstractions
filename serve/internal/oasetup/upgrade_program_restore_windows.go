package oasetup

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// restorablePrograms is the record of the core programs installed before an
// upgrade began. A rollback restores those files, and the restart after the
// rollback accepts their digests alongside the published predecessor roster.
// Only the machine scope keeps one: its folder is writable by administrators
// and SYSTEM alone.
type restorablePrograms struct {
	Version  int                 `json:"version"`
	Programs map[string][]string `json:"programs"`
}

var restorableProgramNames = []string{UpgradeConsoleProgram, WindowlessName, PresenterImage}

func restorableProgramsPath(scope string) (string, error) {
	dir, err := upgradeDirectory(scope)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "restorable-programs.json"), nil
}

// recordRestorablePrograms writes the digests of the programs installed in
// folders. A failure is logged; the rollback restart then relies on the roster.
func recordRestorablePrograms(scope string, folders []string) {
	if scope != "machine" {
		return
	}
	record := restorablePrograms{Version: 1, Programs: map[string][]string{}}
	for _, folder := range folders {
		tools, release, err := HoldUpgradeDirectory(filepath.Join(folder, "tools"))
		if err != nil {
			continue
		}
		for _, name := range restorableProgramNames {
			held, proof, err := OpenUpgradeProgramImage(tools, name, scope, false)
			if err != nil {
				continue
			}
			_ = held.Close()
			record.Programs[name] = append(record.Programs[name], proof.Digest)
		}
		release()
	}
	path, err := restorableProgramsPath(scope)
	if err == nil {
		err = secureMachineDirectories(filepath.Dir(path))
	}
	if err == nil {
		var data []byte
		if data, err = json.Marshal(record); err == nil {
			err = os.WriteFile(path, append(data, '\n'), 0o600)
		}
	}
	if err != nil {
		log.Printf("restorable core programs not recorded: %v", err)
	}
}

// withRestorablePrograms adds the recorded installed digests to earlier. A
// missing, unreadable or untrusted record leaves earlier as it is.
func withRestorablePrograms(scope string, earlier UpgradeProgramOrigins) UpgradeProgramOrigins {
	if scope != "machine" {
		return earlier
	}
	path, err := restorableProgramsPath(scope)
	if err != nil {
		return earlier
	}
	return ReadRestorablePrograms(path, earlier)
}

// ReadRestorablePrograms merges the record at path into earlier when SYSTEM,
// Administrators or TrustedInstaller own the opened file and no other account
// may change it.
func ReadRestorablePrograms(path string, earlier UpgradeProgramOrigins) UpgradeProgramOrigins {
	file, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("restorable core programs not read: %v", err)
		}
		return earlier
	}
	defer file.Close()
	if err := trustedpath.CheckHandle(windows.Handle(file.Fd()), false, trustedpath.MachineOwners()); err != nil {
		log.Printf("restorable core programs record ignored: %v", err)
		return earlier
	}
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		log.Printf("restorable core programs not read: %v", err)
		return earlier
	}
	return MergeRestorablePrograms(data, earlier)
}

func MergeRestorablePrograms(data []byte, earlier UpgradeProgramOrigins) UpgradeProgramOrigins {
	var record restorablePrograms
	if err := json.Unmarshal(data, &record); err != nil || record.Version != 1 {
		log.Printf("restorable core programs record ignored: %v", err)
		return earlier
	}
	merged := make(UpgradeProgramOrigins, len(earlier))
	for name, digests := range earlier {
		merged[name] = make(map[string]struct{}, len(digests))
		for digest := range digests {
			merged[name][digest] = struct{}{}
		}
	}
	for _, name := range restorableProgramNames {
		for _, digest := range record.Programs[name] {
			if !validUpgradeProgramDigest(digest) {
				continue
			}
			if merged[name] == nil {
				merged[name] = make(map[string]struct{})
			}
			merged[name][digest] = struct{}{}
		}
	}
	return merged
}
