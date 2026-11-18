package product

import (
	"encoding/json"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// SourceTitleMemoryFile is the file, in a program's state folder, that keeps
// the last app title proven for each source name.
const SourceTitleMemoryFile = "source-titles.json"

// SourceTitleMemory keeps the last proven app title per source name in a
// file of its own, so a source whose app is gone keeps its name. An
// unreadable file reads as empty and writes one log line.
type SourceTitleMemory struct {
	Path string

	mu     sync.Mutex
	titles map[string]RememberedTitle
}

// RememberedTitle is one proven title and what proved it: exactly one of
// the declaration's Program or its recorded caller, DeclaredBy.
type RememberedTitle struct {
	Title      string `json:"title"`
	Program    string `json:"program,omitempty"`
	DeclaredBy string `json:"declared_by,omitempty"`
}

// valid reports a title with exactly one proof.
func (k RememberedTitle) valid() bool {
	return k.Title != "" && (k.Program == "") != (k.DeclaredBy == "")
}

// same reports a declaration with the same proof: the same program when the
// program proved the title, the same recorded caller when the caller did.
func (k RememberedTitle) same(program, declaredBy string) bool {
	if k.Program != "" {
		return program != "" && SameProgram(k.Program, program)
	}
	return k.DeclaredBy != "" && filepath.IsAbs(declaredBy) && SameProgram(k.DeclaredBy, declaredBy)
}

// sourceTitleRecordLimit bounds the remembered titles record.
const sourceTitleRecordLimit = 1 << 20

type sourceTitleRecord struct {
	Titles map[string]RememberedTitle `json:"titles"`
}

func (m *SourceTitleMemory) load() {
	if m.titles != nil {
		return
	}
	m.titles = map[string]RememberedTitle{}
	if m.Path == "" {
		return
	}
	raw, err := os.ReadFile(m.Path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("source titles: %v", err)
		}
		return
	}
	var record sourceTitleRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		log.Printf("source titles: %s is damaged: %v", m.Path, err)
		return
	}
	for name, kept := range record.Titles {
		if kept.Title = CleanTitle(kept.Title); name != "" && kept.valid() {
			m.titles[name] = kept
		}
	}
}

// Title is the remembered title of name while the program or recorded
// caller that proved it still declares it, or "".
func (m *SourceTitleMemory) Title(name, program, declaredBy string) string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	if kept, ok := m.titles[name]; ok && kept.same(program, declaredBy) {
		return kept.Title
	}
	return ""
}

// Remember keeps the titles proven now, replacing earlier ones by name, and
// writes the file when anything changed.
func (m *SourceTitleMemory) Remember(proven map[string]RememberedTitle) {
	if m == nil || len(proven) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	changed := false
	for name, kept := range proven {
		if kept.Title = CleanTitle(kept.Title); name != "" && kept.valid() && m.titles[name] != kept {
			m.titles[name] = kept
			changed = true
		}
	}
	if !changed || m.Path == "" {
		return
	}
	raw, err := json.Marshal(sourceTitleRecord{Titles: m.titles})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(m.Path), 0o700)
	}
	if err == nil {
		err = cas.ReplaceLimit(m.Path, sourceTitleRecordLimit, raw)
	}
	if err != nil {
		log.Printf("source titles: %v", err)
	}
}

// ProvenSourceTitles is the app title each registration proves now: by its
// program or its recorded caller, never by a remembered or listed title.
func ProvenSourceTitles(sources []SourceRegistration, apps AppTitles) map[string]RememberedTitle {
	out := map[string]RememberedTitle{}
	for _, s := range sources {
		if s.Shipped || s.Hosted || s.Name == "" {
			continue
		}
		if title := apps.title(apps.ByProgram, s.Program); title != "" && s.Program != "" {
			out[s.Name] = RememberedTitle{Title: title, Program: s.Program}
		} else if filepath.IsAbs(s.DeclaredBy) {
			if title := apps.title(apps.ByProgram, s.DeclaredBy); title != "" {
				out[s.Name] = RememberedTitle{Title: title, DeclaredBy: s.DeclaredBy}
			}
		}
	}
	return out
}

// ListedAppTitle is the title the list of things to add in the releases
// table at path (catalog\releases.json) gives app id name, or "". The list is read once per
// change of the file, at most 1 MiB; an unreadable list gives none.
func ListedAppTitle(path, name string) string {
	return listedApps.titles(path)[name]
}

var listedApps listedAppsCache

type listedAppsCache struct {
	mu      sync.Mutex
	path    string
	size    int64
	modTime int64
	byID    map[string]string
}

func (c *listedAppsCache) titles(path string) map[string]string {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID != nil && c.path == path && c.size == info.Size() && c.modTime == info.ModTime().UnixNano() {
		return c.byID
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var table struct {
		Catalog struct {
			Entries []struct {
				Application string `json:"application"`
				Title       string `json:"title"`
			} `json:"entries"`
		} `json:"catalog"`
	}
	if err := json.NewDecoder(io.LimitReader(f, releases.FeedLimit)).Decode(&table); err != nil {
		log.Printf("apps list %s: %v", path, err)
		return nil
	}
	byID := map[string]string{}
	for _, entry := range table.Catalog.Entries {
		if entry.Application != "" {
			byID[entry.Application] = entry.Title
		}
	}
	c.path, c.size, c.modTime, c.byID = path, info.Size(), info.ModTime().UnixNano(), byID
	return byID
}

// ListedAppsPath is the releases table that carries the list of things to
// add for a program installed at exe: the catalog folder of the install
// root, the parent of its folder.
func ListedAppsPath(exe string) string {
	return filepath.Join(releases.CatalogFolder(exe), releases.InstalledTableName)
}
