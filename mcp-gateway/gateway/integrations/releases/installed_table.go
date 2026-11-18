package releases

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// InstalledTableName is the file Setup writes into the installation's
// catalog folder with the integrations table of the release it installs.
const InstalledTableName = "releases.json"

// CatalogFolder is the catalog folder of the installation that holds a
// program at exe: a folder beside the program's tools folder. Setup writes
// the list of things to add and the release's integrations table there.
func CatalogFolder(exe string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(exe)), "catalog")
}

// Row is one row of an integrations table with every field a reader uses.
type Row struct {
	UpgradeCode string   `json:"upgrade_code"`
	App         string   `json:"app,omitempty"`
	Version     string   `json:"version"`
	MinCore     string   `json:"min_core"`
	CoreBelow   string   `json:"core_below,omitempty"`
	Contracts   []string `json:"contracts,omitempty"`
	Title       string   `json:"title,omitempty"`
	EarlierCopy bool     `json:"earlier_copy,omitempty"`
	Machine     bool     `json:"machine,omitempty"`
	File        string   `json:"file,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	Bytes       int64    `json:"bytes,omitempty"`
	ProductCode string   `json:"product_code,omitempty"`
}

// Release is the row in the update functions' form.
func (r Row) Release() Release {
	return Release{UpgradeCode: r.UpgradeCode, App: r.App, Version: r.Version, MinCore: r.MinCore,
		CoreBelow: r.CoreBelow, Contracts: r.Contracts, Title: r.Title, Installable: r.File != ""}
}

var (
	rowVersion     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	rowUpgradeCode = regexp.MustCompile(`^\{[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}\}$`)
)

// installedTablePath is the table file of the running program's own
// installation; tests replace it.
var installedTablePath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(CatalogFolder(exe), InstalledTableName), nil
}

var installedRows = sync.OnceValues(func() ([]Row, bool) {
	path, err := installedTablePath()
	if err != nil {
		log.Printf("integration releases: no installation folder, using the build's table: %v", err)
		return nil, false
	}
	core, _ := embeddedRows()
	return readInstalledTable(path, core)
})

// InstalledRows is the integrations table Setup wrote into the running
// program's installation, when it was written for this build's release.
// ok is false for a missing or unreadable file and for one of another
// release; the caller then uses its embedded table. Each case writes one
// log line. A malformed row is left out with a log line.
func InstalledRows() (rows []Row, ok bool) { return installedRows() }

// InstalledRowsAt is InstalledRows for a program at exe, read now.
func InstalledRowsAt(exe string) ([]Row, bool) {
	core, _ := embeddedRows()
	return readInstalledTable(filepath.Join(CatalogFolder(exe), InstalledTableName), core)
}

func readInstalledTable(path, core string) ([]Row, bool) {
	data, err := readLimited(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		log.Printf("integration releases: %s is not installed, using the build's table", path)
		return nil, false
	}
	if err != nil {
		log.Printf("integration releases: %s unreadable, using the build's table: %v", path, err)
		return nil, false
	}
	var doc struct {
		ReleaseTag   string            `json:"release_tag"`
		Integrations []json.RawMessage `json:"integrations"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		log.Printf("integration releases: %s unreadable, using the build's table: %v", path, err)
		return nil, false
	}
	if written := strings.TrimPrefix(doc.ReleaseTag, "v"); core == "" || written != core {
		log.Printf("integration releases: %s is for release %q and this build is %q, using the build's table", path, written, core)
		return nil, false
	}
	rows := make([]Row, 0, len(doc.Integrations))
	for i, raw := range doc.Integrations {
		var row Row
		if err := json.Unmarshal(raw, &row); err != nil {
			log.Printf("integration releases: %s row %d left out: %v", path, i, err)
			continue
		}
		if err := row.check(); err != nil {
			log.Printf("integration releases: %s row %d left out: %v", path, i, err)
			continue
		}
		rows = append(rows, row)
	}
	return rows, true
}

func (r Row) check() error {
	if !rowUpgradeCode.MatchString(r.UpgradeCode) || !rowVersion.MatchString(r.Version) || !rowVersion.MatchString(r.MinCore) ||
		(r.CoreBelow != "" && !rowVersion.MatchString(r.CoreBelow)) {
		return fmt.Errorf("upgrade code, version, min_core or core_below is malformed")
	}
	if r.File != "" && (filepath.Base(r.File) != r.File || strings.ContainsAny(r.File, `/\:`)) {
		return fmt.Errorf("file %q is named outside its folder", r.File)
	}
	return nil
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}
