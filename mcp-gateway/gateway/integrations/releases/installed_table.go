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
// A program inside a macOS app bundle, <tools>/<name>.app/Contents/MacOS,
// counts as a program of the folder that holds the bundle.
func CatalogFolder(exe string) string {
	tools := filepath.Dir(exe)
	if contents := filepath.Dir(tools); filepath.Base(tools) == "MacOS" && filepath.Base(contents) == "Contents" &&
		strings.HasSuffix(filepath.Dir(contents), ".app") {
		tools = filepath.Dir(filepath.Dir(contents))
	}
	return filepath.Join(filepath.Dir(tools), "catalog")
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
	// KeepsHostFiles is the package's declaration that it replaces no file
	// of its app.
	KeepsHostFiles bool `json:"keeps_host_files,omitempty"`
	// InstallerURL is the https address the package downloads from when no
	// copy is beside Setup, and Publisher the publisher subject its
	// signature names; both are empty in a table that names neither.
	InstallerURL string `json:"installer_url,omitempty"`
	Publisher    string `json:"publisher,omitempty"`
}

// Release is the row in the update functions' form.
func (r Row) Release() Release {
	return Release{UpgradeCode: r.UpgradeCode, App: r.App, Version: r.Version, MinCore: r.MinCore,
		CoreBelow: r.CoreBelow, Contracts: r.Contracts, Title: r.Title, Installable: r.File != "", ProductCode: r.ProductCode}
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

// installedReleaseTable is the release and rows of the table Setup wrote into
// the running program's installation; ok is false when readInstalledRelease
// refuses it.
var installedReleaseTable = sync.OnceValues(func() (installedRelease, bool) {
	path, err := installedTablePath()
	if err != nil {
		log.Printf("integration releases: no installation folder, using the build's table: %v", err)
		return installedRelease{}, false
	}
	core, _ := embeddedRows()
	return readInstalledRelease(path, core)
})

// installedRelease is one installed table: the release Setup wrote it for
// and its rows.
type installedRelease struct {
	core string
	rows []Row
}

// InstalledRows is the integrations table Setup wrote into the running
// program's installation, when it was written for this build's release or a
// later one. ok is false for a missing or unreadable file and for one of an
// earlier release; the caller then uses its embedded table. Each case writes
// one log line. A malformed row is left out with a log line.
func InstalledRows() (rows []Row, ok bool) {
	table, ok := installedReleaseTable()
	return table.rows, ok
}

// InstalledCore is the release of the table InstalledRows reads: the core
// version Setup installed. A preview carries the number of the release it
// precedes while the build's own pins still name the last published one.
func InstalledCore() (core string, ok bool) {
	table, ok := installedReleaseTable()
	return table.core, ok
}

// InstalledReleaseAt is InstalledCore and InstalledRows for a program at
// exe, read now.
func InstalledReleaseAt(exe string) (core string, rows []Row, ok bool) {
	embedded, _ := embeddedRows()
	table, ok := readInstalledRelease(filepath.Join(CatalogFolder(exe), InstalledTableName), embedded)
	return table.core, table.rows, ok
}

func readInstalledTable(path, core string) ([]Row, bool) {
	table, ok := readInstalledRelease(path, core)
	return table.rows, ok
}

// readInstalledRelease reads the table at path when it was written for the
// release core, the build's embedded release, or a later one: Setup writes
// it with the core it installs, and a preview's core is the release after
// the one its pins name.
func readInstalledRelease(path, core string) (installedRelease, bool) {
	data, err := readLimited(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		log.Printf("integration releases: %s is not installed, using the build's table", path)
		return installedRelease{}, false
	}
	if err != nil {
		log.Printf("integration releases: %s unreadable, using the build's table: %v", path, err)
		return installedRelease{}, false
	}
	tag, rows, err := parseRows(path, data)
	if err != nil {
		log.Printf("integration releases: %s unreadable, using the build's table: %v", path, err)
		return installedRelease{}, false
	}
	if core == "" || !rowVersion.MatchString(tag) || VersionBelow(tag, core) {
		log.Printf("integration releases: %s is for release %q and this build is %q, using the build's table", path, tag, core)
		return installedRelease{}, false
	}
	return installedRelease{core: tag, rows: rows}, true
}

// parseRows reads an integrations table: its release and the rows that
// read. A malformed row is left out with a log line naming source.
func parseRows(source string, data []byte) (string, []Row, error) {
	var doc struct {
		ReleaseTag   string            `json:"release_tag"`
		Integrations []json.RawMessage `json:"integrations"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", nil, err
	}
	rows := make([]Row, 0, len(doc.Integrations))
	for i, raw := range doc.Integrations {
		var row Row
		if err := json.Unmarshal(raw, &row); err != nil {
			log.Printf("integration releases: %s row %d left out: %v", source, i, err)
			continue
		}
		if err := row.check(); err != nil {
			log.Printf("integration releases: %s row %d left out: %v", source, i, err)
			continue
		}
		rows = append(rows, row)
	}
	return strings.TrimPrefix(doc.ReleaseTag, "v"), rows, nil
}

func (r Row) check() error {
	if !rowUpgradeCode.MatchString(r.UpgradeCode) || !rowVersion.MatchString(r.Version) || !rowVersion.MatchString(r.MinCore) ||
		(r.CoreBelow != "" && !rowVersion.MatchString(r.CoreBelow)) {
		return fmt.Errorf("upgrade code, version, min_core or core_below is malformed")
	}
	if r.File != "" && (filepath.Base(r.File) != r.File || strings.ContainsAny(r.File, `/\:`)) {
		return fmt.Errorf("file %q is named outside its folder", r.File)
	}
	if r.InstallerURL != "" && (!strings.HasPrefix(r.InstallerURL, "https://") || strings.ContainsAny(r.InstallerURL, " \t\r\n")) {
		return fmt.Errorf("installer address %q is not an https address", r.InstallerURL)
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
