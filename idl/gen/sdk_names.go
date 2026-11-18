package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// sdkNames is idl/sdk_names.tsv, the names a generated SDK takes from outside
// the derivation of typed resolution (rulings 2026-11-24 generated-only-2, 1).
// Kind name gives the base words of a service's resolver and contract
// constant; kind client names how a resolver builds the client callers get
// today when that client lives outside the generated package.
type sdkNames struct {
	path string
	rows []sdkNameRow
}

type sdkNameRow struct {
	Line                    int
	Wire, Lang, Kind, Value string
	// Context is a Go client row's context form (rulings 2026-11-24
	// generated-only-3, 2): first, suffix, or first,suffix for a hand type
	// with both, and empty for a type whose calls take no context.
	Context string
}

var sdkNameLanguages = map[string]bool{"go": true, "python": true, "cpp": true, "rust": true, "javascript": true}

var sdkBaseWords = regexp.MustCompile(`^(?:[A-Z][a-z0-9]*)+$`)

// readSDKNames reads the table at path. An absent file is an empty table.
func readSDKNames(path string) (*sdkNames, error) {
	names := &sdkNames{path: path}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	seen := map[[3]string]int{}
	scan := bufio.NewScanner(f)
	for line := 1; scan.Scan(); line++ {
		text := strings.TrimRight(scan.Text(), "\r")
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		cols := strings.Split(text, "\t")
		if len(cols) != 4 && len(cols) != 5 {
			return nil, fmt.Errorf("%s:%d: a row has four tab-separated columns: wire name, language, kind, value; a Go client row may add a fifth, its context form", path, line)
		}
		row := sdkNameRow{Line: line, Wire: cols[0], Lang: cols[1], Kind: cols[2], Value: cols[3]}
		if len(cols) == 5 {
			row.Context = cols[4]
			if row.Lang != "go" || row.Kind != "client" {
				return nil, fmt.Errorf("%s:%d: only a Go client row has a context form", path, line)
			}
			if !sdkContextForms[row.Context] {
				return nil, fmt.Errorf("%s:%d: unknown context form %q; the forms are first, suffix and first,suffix", path, line, row.Context)
			}
		}
		if _, _, _, err := resolveWireParts(row.Wire); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if !sdkNameLanguages[row.Lang] {
			return nil, fmt.Errorf("%s:%d: unknown language %q", path, line, row.Lang)
		}
		switch row.Kind {
		case "name":
			if !sdkBaseWords.MatchString(row.Value) {
				return nil, fmt.Errorf("%s:%d: a name row's value is base words such as StorageWriter", path, line)
			}
		case "client":
			if strings.TrimSpace(row.Value) == "" {
				return nil, fmt.Errorf("%s:%d: a client row names its constructor", path, line)
			}
		default:
			return nil, fmt.Errorf("%s:%d: unknown kind %q; the kinds are name and client", path, line, row.Kind)
		}
		if row.Lang == "go" && row.Kind == "client" {
			if err := checkClientContext(filepath.Dir(filepath.Dir(path)), row); err != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, line, err)
			}
		}
		key := [3]string{row.Wire, row.Lang, row.Kind}
		if first, ok := seen[key]; ok {
			return nil, fmt.Errorf("%s:%d: repeats the %s %s row of line %d", path, line, row.Lang, row.Kind, first)
		}
		seen[key] = line
		names.rows = append(names.rows, row)
	}
	return names, scan.Err()
}

// sdkNamesFor reads idl/sdk_names.tsv of the repository holding definition.
// A definition outside a repository has an empty table.
func sdkNamesFor(definition string) (*sdkNames, error) {
	dir, err := filepath.Abs(filepath.Dir(definition))
	if err != nil {
		return nil, err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "idl", "gen", "go.mod")); err == nil {
			return readSDKNames(filepath.Join(dir, "idl", "sdk_names.tsv"))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return &sdkNames{}, nil
		}
		dir = parent
	}
}

func (n *sdkNames) value(wire, lang, kind string) (string, bool) {
	if n == nil {
		return "", false
	}
	for _, r := range n.rows {
		if r.Wire == wire && r.Lang == lang && r.Kind == kind {
			return r.Value, true
		}
	}
	return "", false
}

// checkKnown refuses a row of lang whose wire name no covered service has.
func (n *sdkNames) checkKnown(lang string, known map[string]bool) error {
	if n == nil {
		return nil
	}
	for _, r := range n.rows {
		if r.Lang == lang && !known[r.Wire] {
			return fmt.Errorf("%s:%d: no covered service has the wire name %s", n.path, r.Line, r.Wire)
		}
	}
	return nil
}
