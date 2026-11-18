package oasetup

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// ParseUpgradePackagePrograms reads the new MSI's private OaPackagePrograms
// argument. Package membership is independent of predecessor ownership.
func ParseUpgradePackagePrograms(value string) (map[string]string, error) {
	if len(value) < 1 || len(value) > 4096 {
		return nil, errors.New("invalid upgrade package program list size")
	}
	entries := strings.Split(value, "|")
	if len(entries) > 15 {
		return nil, errors.New("too many upgrade package programs")
	}
	programs := make(map[string]string, len(entries))
	previous := ""
	for _, entry := range entries {
		name, digest, ok := strings.Cut(entry, "=")
		if !ok || name <= previous || !slices.Contains(UpgradeProcessNames, name) || !validUpgradeProgramDigest(digest) {
			return nil, errors.New("invalid upgrade package program entry")
		}
		programs[name] = digest
		previous = name
	}
	return programs, nil
}

type UpgradePredecessorProgram struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	MSI      string `json:"msi_sha256"`
	Name     string `json:"name"`
	Digest   string `json:"digest"`
}

var upgradePredecessorVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-preview\.[0-9]{8}\.[0-9]+)?$`)

// The reviewed table ships verbatim; installer/build.py finds these bytes in
// the compiled runtime before the core MSI is accepted.
//
//go:embed upgrade_predecessors.json
var EmbeddedUpgradePredecessorPrograms []byte

func CurrentUpgradePredecessorPrograms() (UpgradeProgramOrigins, error) {
	if len(EmbeddedUpgradePredecessorPrograms) == 0 {
		return nil, errors.New("the verified core MSI predecessor roster is unavailable")
	}
	switch runtime.GOARCH {
	case "amd64":
		return ReadUpgradePredecessorPrograms(EmbeddedUpgradePredecessorPrograms, "windows-x64")
	case "arm64":
		return ReadUpgradePredecessorPrograms(EmbeddedUpgradePredecessorPrograms, "windows-arm64")
	default:
		return nil, errors.New("no core predecessor proof for this platform")
	}
}

// Read the reviewed build input, never a package selected at install time.
// Different earlier packages can have the same digest, but a package and
// platform can name only one MSI and one digest per program.
func ReadUpgradePredecessorPrograms(data []byte, platform string) (UpgradeProgramOrigins, error) {
	var rows []UpgradePredecessorProgram
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		return nil, err
	}
	canonical, err := json.MarshalIndent(rows, "", "  ")
	if err != nil || len(rows) == 0 || !bytes.Equal(append(canonical, '\n'), data) {
		return nil, errors.New("noncanonical core predecessor program table")
	}
	type packageKey struct{ version, platform string }
	packages := make(map[packageKey]string)
	seen := make(map[packageKey]map[string]bool)
	origins := make(UpgradeProgramOrigins)
	for _, row := range rows {
		if !upgradePredecessorVersion.MatchString(row.Version) ||
			(row.Platform != "windows-x64" && row.Platform != "windows-arm64") ||
			!validUpgradeProgramDigest("sha256:"+row.MSI) || !validUpgradeProgramDigest(row.Digest) ||
			!slices.Contains(UpgradeProcessNames, row.Name) {
			return nil, errors.New("invalid core predecessor program row")
		}
		key := packageKey{version: row.Version, platform: row.Platform}
		if msi, configured := packages[key]; configured && msi != row.MSI {
			return nil, errors.New("core predecessor names multiple MSI packages")
		}
		if seen[key] == nil {
			seen[key] = make(map[string]bool)
		}
		if seen[key][row.Name] {
			return nil, errors.New("repeated core predecessor program")
		}
		packages[key], seen[key][row.Name] = row.MSI, true
		if row.Platform == platform {
			if origins[row.Name] == nil {
				origins[row.Name] = make(map[string]struct{})
			}
			origins[row.Name][row.Digest] = struct{}{}
		}
	}
	if len(origins) == 0 {
		return nil, errors.New("no core predecessor proof for this platform")
	}
	return origins, nil
}
