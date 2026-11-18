package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Program custody is separate from the v1 DLL record and directory. Older
// installers scan the v1 directory and must never see a v2 program there.
const upgradeProgramAsideFolder = ".openabstractions-upgrade-v2"

type upgradeProgramEntry struct {
	Key    string `json:"key"`
	Digest string `json:"digest"`
}

type upgradeProgramProof struct {
	Version   int                            `json:"version"`
	Scope     string                         `json:"scope"`
	Record    string                         `json:"record"`
	Installer processIdentity                `json:"installer"`
	Mover     processIdentity                `json:"mover"`
	Begun     time.Time                      `json:"begun"`
	Tools     string                         `json:"tools"`
	Root      string                         `json:"root"`
	Aside     string                         `json:"aside"`
	Programs  map[string]upgradeProgramEntry `json:"programs"`
	Committed bool                           `json:"committed"`
}

// The caller holds the existing scope lock across reading the proof,
// validating the admitted installer and making any corresponding change.
type upgradeProgramLedger struct {
	env   exclusionEnv
	scope string
	path  string
}

func (l upgradeProgramLedger) proofPath(record string) (string, error) {
	if !validUpgradeAsideRecord(record) {
		return "", errors.New("invalid upgrade program record name")
	}
	return filepath.Join(filepath.Dir(l.path), "programs-v2-"+record+".json"), nil
}

func (l upgradeProgramLedger) load(record string) (*upgradeProgramProof, error) {
	path, err := l.proofPath(record)
	if err != nil {
		return nil, err
	}
	data, err := l.env.read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > exclusionMaxBytes {
		return nil, errors.New("upgrade program proof is too large")
	}
	if err := l.env.trusted(path, l.scope); err != nil {
		return nil, err
	}
	return decodeUpgradeProgramProof(data, l.scope, record)
}

func (l upgradeProgramLedger) store(proof *upgradeProgramProof) error {
	path, err := l.proofPath(proof.Record)
	if err != nil {
		return err
	}
	data, err := encodeUpgradeProgramProof(proof, l.scope, proof.Record)
	if err != nil {
		return err
	}
	return l.env.writeUpgradeSidecar(path, l.scope, data)
}

func decodeUpgradeProgramProof(data []byte, scope, record string) (*upgradeProgramProof, error) {
	if len(data) > exclusionMaxBytes {
		return nil, errors.New("upgrade program proof is too large")
	}
	var proof upgradeProgramProof
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return nil, err
	}
	canonical, err := encodeUpgradeProgramProof(&proof, scope, record)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, canonical) {
		return nil, errors.New("upgrade program proof is not canonical")
	}
	return &proof, nil
}

func encodeUpgradeProgramProof(proof *upgradeProgramProof, scope, record string) ([]byte, error) {
	if proof.Version != 2 || (scope != "user" && scope != "machine") || proof.Scope != scope ||
		proof.Record != record || !validUpgradeAsideRecord(record) ||
		proof.Installer.PID == 0 || proof.Installer.Created < 0 ||
		proof.Mover.PID == 0 || proof.Mover.Created <= 0 || proof.Begun.IsZero() ||
		proof.Begun.Location() != time.UTC ||
		upgradeAsideName(&upgradeExclusion{Installer: proof.Installer, Begun: proof.Begun}) != record ||
		!validUpgradeProgramKey(proof.Tools) || !validUpgradeProgramKey(proof.Root) || !validUpgradeProgramKey(proof.Aside) ||
		len(proof.Programs) < 1 || len(proof.Programs) > 15 {
		return nil, errors.New("invalid upgrade program proof")
	}
	for name, entry := range proof.Programs {
		if !slices.Contains(upgradeProcessNames, name) || !validUpgradeProgramKey(entry.Key) || !validUpgradeProgramDigest(entry.Digest) {
			return nil, errors.New("invalid program entry in upgrade proof")
		}
	}
	data, err := json.Marshal(proof)
	if err != nil {
		return nil, err
	}
	if len(data) > exclusionMaxBytes {
		return nil, errors.New("upgrade program proof is too large")
	}
	return data, nil
}

func validUpgradeProgramKey(key string) bool { return len(key) >= 1 && len(key) <= 256 }

func validUpgradeProgramDigest(digest string) bool {
	value, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
