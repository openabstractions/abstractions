package releases

import (
	_ "embed"
	"encoding/json"
	"log"
	"strings"
	"sync"
)

// tableJSON is the build's copy of the release tag and the integrations
// table monitor's Setup carries.
//
//go:embed releases.json
var tableJSON []byte

type tableRow struct {
	UpgradeCode string   `json:"upgrade_code"`
	App         string   `json:"app"`
	Version     string   `json:"version"`
	MinCore     string   `json:"min_core"`
	CoreBelow   string   `json:"core_below"`
	Contracts   []string `json:"contracts"`
	Title       string   `json:"title"`
	File        string   `json:"file"`
	ProductCode string   `json:"product_code"`
}

var embeddedRows = sync.OnceValues(func() (string, []Release) { return parseTable(tableJSON) })

// table is the installed table and its release when Setup wrote one for this
// release or a later one, else the build's own.
var table = sync.OnceValues(func() (string, []Release) {
	core, embedded := embeddedRows()
	rows, ok := InstalledRows()
	if !ok {
		return core, embedded
	}
	core, _ = InstalledCore()
	out := make([]Release, len(rows))
	for i, row := range rows {
		out[i] = row.Release()
	}
	return core, out
})

// parseTable reads a table document. An unreadable document reads as an
// empty table: no integration then waits for an update.
func parseTable(data []byte) (string, []Release) {
	var doc struct {
		ReleaseTag   string     `json:"release_tag"`
		Integrations []tableRow `json:"integrations"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		log.Printf("integration releases: table unreadable, no integration waits for an update: %v", err)
		return "", nil
	}
	out := make([]Release, 0, len(doc.Integrations))
	for _, r := range doc.Integrations {
		out = append(out, Release{UpgradeCode: r.UpgradeCode, App: r.App, Version: r.Version, MinCore: r.MinCore,
			CoreBelow: r.CoreBelow, Contracts: r.Contracts, Title: r.Title, Installable: r.File != "", ProductCode: r.ProductCode})
	}
	return strings.TrimPrefix(doc.ReleaseTag, "v"), out
}

// TitleOf is the title the release table gives app, or "".
func TitleOf(app string) string {
	_, table := Table()
	for _, release := range table {
		if release.App == app && release.Title != "" {
			return release.Title
		}
	}
	return ""
}

// Table is this build's core version and its integrations release table:
// the release and rows installed beside the program, else the build's.
func Table() (core string, releases []Release) { return table() }
