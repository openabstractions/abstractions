package releases

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// EnginePackageRow is one engine package archive a release publishes: the
// package root of a package that carries its own provider, zipped after its
// program was signed. Name and Version are the package's catalogue name and
// version; File is the release asset, at URL, with its SHA-256 and size.
type EnginePackageRow struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	File    string `json:"file"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

var rowSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (r EnginePackageRow) check() error {
	switch {
	case r.Name == "" || r.Version == "":
		return errors.New("name or version is empty")
	case r.File == "" || filepath.Base(r.File) != r.File || strings.ContainsAny(r.File, `/\:`):
		return fmt.Errorf("file %q is named outside its folder", r.File)
	case !strings.HasPrefix(r.URL, "https://") || !strings.HasSuffix(r.URL, "/"+r.File):
		return fmt.Errorf("url %q is no https address of %s", r.URL, r.File)
	case !rowSHA256.MatchString(r.SHA256) || r.Bytes <= 0:
		return errors.New("sha256 or bytes is malformed")
	}
	return nil
}

// installedEnginePackages are the engine package rows of the table Setup
// wrote into the running program's installation for this build's release.
// A missing, unreadable or other release's table gives none, as does a
// table without engine packages; each case writes one log line, and a
// malformed row is left out with a log line.
func installedEnginePackages() []EnginePackageRow {
	path, err := installedTablePath()
	if err != nil {
		log.Printf("engine package releases: no installation folder: %v", err)
		return nil
	}
	core, _ := Table()
	return readEnginePackages(path, core)
}

// EnginePackageOf is the installed table's row of the engine package name at
// version.
func EnginePackageOf(name, version string) (EnginePackageRow, bool) {
	for _, row := range installedEnginePackages() {
		if row.Name == name && row.Version == version {
			return row, true
		}
	}
	return EnginePackageRow{}, false
}

// EnginePackagesAt is installedEnginePackages for the table at path, read
// for the release core.
func EnginePackagesAt(path, core string) []EnginePackageRow { return readEnginePackages(path, core) }

func readEnginePackages(path, core string) []EnginePackageRow {
	data, err := readLimited(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		log.Printf("engine package releases: %s is not installed", path)
		return nil
	}
	if err != nil {
		log.Printf("engine package releases: %s unreadable: %v", path, err)
		return nil
	}
	var doc struct {
		ReleaseTag     string            `json:"release_tag"`
		EnginePackages []json.RawMessage `json:"engine_packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		log.Printf("engine package releases: %s unreadable: %v", path, err)
		return nil
	}
	if written := strings.TrimPrefix(doc.ReleaseTag, "v"); core == "" || written != core {
		log.Printf("engine package releases: %s is for release %q and this build is %q", path, written, core)
		return nil
	}
	rows := make([]EnginePackageRow, 0, len(doc.EnginePackages))
	for i, raw := range doc.EnginePackages {
		var row EnginePackageRow
		if err := json.Unmarshal(raw, &row); err != nil {
			log.Printf("engine package releases: %s row %d left out: %v", path, i, err)
			continue
		}
		row.SHA256 = strings.ToLower(row.SHA256)
		if err := row.check(); err != nil {
			log.Printf("engine package releases: %s row %d left out: %v", path, i, err)
			continue
		}
		rows = append(rows, row)
	}
	return rows
}
