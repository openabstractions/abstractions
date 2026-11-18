package oasetup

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
const UpgradeProgramAsideFolder = ".openabstractions-upgrade-v2"

type UpgradeProgramEntry struct {
	Key    string `json:"key"`
	Digest string `json:"digest"`
}

type UpgradeProgramProof struct {
	Version   int                            `json:"version"`
	Scope     string                         `json:"scope"`
	Record    string                         `json:"record"`
	Installer ProcessIdentity                `json:"installer"`
	Mover     ProcessIdentity                `json:"mover"`
	Begun     time.Time                      `json:"begun"`
	Tools     string                         `json:"tools"`
	Root      string                         `json:"root"`
	Aside     string                         `json:"aside"`
	Programs  map[string]UpgradeProgramEntry `json:"programs"`
	Committed bool                           `json:"committed"`
}

// The caller holds the existing scope lock across reading the proof,
// validating the admitted installer and making any corresponding change.
type UpgradeProgramLedger struct {
	Env   ExclusionEnv
	Scope string
	Path  string
}

func (l UpgradeProgramLedger) ProofPath(record string) (string, error) {
	if !validUpgradeAsideRecord(record) {
		return "", errors.New("invalid upgrade program record name")
	}
	return filepath.Join(filepath.Dir(l.Path), "programs-v2-"+record+".json"), nil
}

func (l UpgradeProgramLedger) Load(record string) (*UpgradeProgramProof, error) {
	path, err := l.ProofPath(record)
	if err != nil {
		return nil, err
	}
	data, err := l.Env.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("upgrade program proof is too large")
	}
	if err := l.Env.Trusted(path, l.Scope); err != nil {
		return nil, err
	}
	return DecodeUpgradeProgramProof(data, l.Scope, record)
}

func (l UpgradeProgramLedger) Store(proof *UpgradeProgramProof) error {
	path, err := l.ProofPath(proof.Record)
	if err != nil {
		return err
	}
	data, err := EncodeUpgradeProgramProof(proof, l.Scope, proof.Record)
	if err != nil {
		return err
	}
	return l.Env.WriteUpgradeSidecar(path, l.Scope, data)
}

func DecodeUpgradeProgramProof(data []byte, scope, record string) (*UpgradeProgramProof, error) {
	if len(data) > ExclusionMaxBytes {
		return nil, errors.New("upgrade program proof is too large")
	}
	var proof UpgradeProgramProof
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return nil, err
	}
	canonical, err := EncodeUpgradeProgramProof(&proof, scope, record)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, canonical) {
		return nil, errors.New("upgrade program proof is not canonical")
	}
	return &proof, nil
}

func EncodeUpgradeProgramProof(proof *UpgradeProgramProof, scope, record string) ([]byte, error) {
	if proof.Version != 2 || (scope != "user" && scope != "machine") || proof.Scope != scope ||
		proof.Record != record || !validUpgradeAsideRecord(record) ||
		proof.Installer.PID == 0 || proof.Installer.Created < 0 ||
		proof.Mover.PID == 0 || proof.Mover.Created <= 0 || proof.Begun.IsZero() ||
		proof.Begun.Location() != time.UTC ||
		UpgradeAsideName(&UpgradeExclusion{Installer: proof.Installer, Begun: proof.Begun}) != record ||
		!validUpgradeProgramKey(proof.Tools) || !validUpgradeProgramKey(proof.Root) || !validUpgradeProgramKey(proof.Aside) ||
		len(proof.Programs) < 1 || len(proof.Programs) > 15 {
		return nil, errors.New("invalid upgrade program proof")
	}
	for name, entry := range proof.Programs {
		if !slices.Contains(UpgradeProcessNames, name) || !validUpgradeProgramKey(entry.Key) || !validUpgradeProgramDigest(entry.Digest) {
			return nil, errors.New("invalid program entry in upgrade proof")
		}
	}
	data, err := json.Marshal(proof)
	if err != nil {
		return nil, err
	}
	if len(data) > ExclusionMaxBytes {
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
