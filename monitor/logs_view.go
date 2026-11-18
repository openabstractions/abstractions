package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The Logs page's data (architect ruling C3 of 2026-11-23, LOG-V1 to LOG-V4):
// /logs/view reads the logging service's unified view,
// abstraction.logging/view@1, for the browser. mode=read reads newest first
// from the window's end or the page's next cursor; mode=follow waits on the
// page's follow cursor for later rows. The service merges OA records and the
// platform's native logs and decides each row under its own right; the Panel
// only turns rows into words.

// viewContract is the logging service's unified view.
const viewContract = "abstraction.logging/view@1"

const (
	// logsPageRows is a read's default page; the service allows 1..256.
	logsPageRows = 100
	// logsReadWait bounds one Read; the service stops scanning before it.
	logsReadWait = 10 * time.Second
	// logsMaxFollowWait bounds one Observe the browser asks for.
	logsMaxFollowWait = 25 * time.Second
	// logsMaxCursor is view@1's cursor bound.
	logsMaxCursor = 32 << 10
)

// logsSourceNames are the native sources' names a person reads. The ids
// are the logging service's fixed source ids (native_sources.go).
var logsSourceNames = map[string]string{
	"windows/application":  "Windows Application log",
	"windows/system":       "Windows System log",
	"windows/security":     "Windows Security log",
	"linux/system-journal": "System journal",
	"linux/user-journal":   "Your user journal",
	"macos/oslog":          "macOS unified log",
}

// logsSourceName is a source id's name, or the id when it has none.
func logsSourceName(id string) string {
	if name, ok := logsSourceNames[id]; ok {
		return name
	}
	return id
}

// logsRow is one row as the page shows it.
type logsRow struct {
	Source     string            `json:"source"`
	SourceName string            `json:"sourceName,omitempty"`
	Program    string            `json:"program,omitempty"`
	Provider   string            `json:"writer,omitempty"`
	Tier       string            `json:"store"`
	Time       string            `json:"time"`
	Level      int64             `json:"level"`
	Message    string            `json:"message"`
	Attrs      map[string]string `json:"attrs,omitempty"`
	// Crash marks a crash record (LOG-S18): its kind and value.
	Crash *logsCrash `json:"crash,omitempty"`
	// Context is an error-context record's mark (LOG-S16): before_error,
	// after_error or context_other.
	Context string `json:"context,omitempty"`
}

type logsCrash struct {
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
}

// logsView is one page of the view.
type logsView struct {
	Outcome string    `json:"outcome"`
	Rows    []logsRow `json:"rows"`
	Next    string    `json:"next"`
	Follow  string    `json:"follow"`
	AtEnd   bool      `json:"atEnd"`
	Gaps    []string  `json:"gaps"`
	Refused []string  `json:"refused"`
	// Notice is one plain sentence naming what was refused and where rows
	// may be missing; empty when neither.
	Notice    string `json:"notice,omitempty"`
	CheckedAt string `json:"checkedAt"`
}

// logsRowOf turns one view row into the page's row.
func logsRowOf(row wire.ViewRow) logsRow {
	out := logsRow{Source: row.Source, Program: row.Program, Tier: string(row.Tier), Time: row.Record.Time, Level: row.Record.Level,
		Message: row.Record.Msg, Attrs: row.Record.Attrs}
	if row.Source != "oa" {
		out.SourceName = logsSourceName(row.Source)
		if row.Producer != nil {
			out.Provider = row.Producer.Provider
			if out.Provider == "" && row.Producer.Program != "" {
				out.Provider = filepath.Base(row.Producer.Program)
			}
		}
	}
	if row.Record.Msg == "crash" && row.Record.Level >= wire.CrashLevel {
		out.Crash = &logsCrash{Kind: row.Record.Attrs["crash.kind"], Value: row.Record.Attrs["crash.value"]}
	}
	switch mark := row.Record.Attrs["logging.context"]; mark {
	case "before_error", "after_error", "context_other":
		out.Context = mark
	}
	return out
}

// logsNotice says in one sentence which named items the reader may not read
// and which sources may have lost or repeated rows.
func logsNotice(refused, gaps []string) string {
	name := func(item string) string {
		if _, ok := logsSourceNames[item]; ok {
			return logsSourceName(item)
		}
		if base := strings.TrimSuffix(filepath.Base(item), filepath.Ext(item)); base != "" && base != "." {
			return base
		}
		return item
	}
	names := func(items []string) string {
		words := make([]string, 0, len(items))
		for _, item := range items {
			words = append(words, name(item))
		}
		return strings.Join(words, ", ")
	}
	var parts []string
	if len(refused) > 0 {
		parts = append(parts, "no permission lets this Panel read "+names(refused))
	}
	if len(gaps) > 0 {
		parts = append(parts, "rows may be missing from "+names(gaps))
	}
	if len(parts) == 0 {
		return ""
	}
	sentence := strings.Join(parts, ", and ")
	return strings.ToUpper(sentence[:1]) + sentence[1:] + "."
}

// logsSelection reads the page's filter: one program, one native source, or
// all (every program the Panel may read and this platform's native sources),
// with level, text and the window.
func logsSelection(r *http.Request) (wire.ViewSelection, error) {
	q := r.URL.Query()
	selection := wire.ViewSelection{Programs: []string{}, Sources: []string{}, IncludeOA: true}
	program, source := q.Get("program"), q.Get("source")
	switch {
	case program != "" && source != "":
		return selection, errors.New("choose one program or one source")
	case program != "":
		if len(program) > 1024 || !utf8.ValidString(program) {
			return selection, errors.New("invalid program")
		}
		selection.Programs = []string{program}
	case source != "":
		if _, ok := logsSourceNames[source]; !ok {
			return selection, errors.New("unknown source")
		}
		selection.IncludeOA, selection.Sources = false, []string{source}
	default:
		selection.Sources = nativeLogSources()
	}
	if text := q.Get("level"); text != "" {
		level, err := strconv.ParseInt(text, 10, 64)
		if err != nil || level < -100 || level > 100 {
			return selection, errors.New("invalid level")
		}
		selection.MinLevel = &level
	}
	if text := q.Get("text"); text != "" {
		if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 256 {
			return selection, errors.New("invalid text: at most 256 characters")
		}
		selection.Text = text
	}
	since := time.Now().Add(-time.Hour)
	if text := q.Get("since"); text != "" {
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return selection, errors.New("invalid since: RFC 3339 required")
		}
		since = at
	}
	selection.Since = since.UTC().Format(time.RFC3339Nano)
	if text := q.Get("until"); text != "" {
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return selection, errors.New("invalid until: RFC 3339 required")
		}
		if !since.Before(at) {
			return selection, errors.New("the window must start before it ends")
		}
		selection.Until = at.UTC().Format(time.RFC3339Nano)
	}
	return selection, nil
}

// logsView serves /logs/view.
func (p *servicePanel) logsView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	selection, err := logsSelection(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cursor := q.Get("cursor")
	if len(cursor) > logsMaxCursor || !utf8.ValidString(cursor) {
		http.Error(w, "invalid cursor", http.StatusBadRequest)
		return
	}
	count := int64(logsPageRows)
	if text := q.Get("count"); text != "" {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil || n < 1 || n > 256 {
			http.Error(w, "invalid count: 1 to 256", http.StatusBadRequest)
			return
		}
		count = n
	}
	follow := false
	switch q.Get("mode") {
	case "", "read":
	case "follow":
		follow = true
	default:
		http.Error(w, "invalid mode: read or follow", http.StatusBadRequest)
		return
	}
	wait := 10 * time.Second
	if text := q.Get("wait"); text != "" {
		ms, err := strconv.ParseInt(text, 10, 64)
		if err != nil || ms < 0 || time.Duration(ms)*time.Millisecond > logsMaxFollowWait {
			http.Error(w, "invalid wait: 0 to 25000 milliseconds", http.StatusBadRequest)
			return
		}
		wait = time.Duration(ms) * time.Millisecond
	}
	budget := logsReadWait
	if follow {
		budget = wait + 5*time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), budget+5*time.Second)
	defer cancel()
	binding, err := panelMachine().ResolveService(ctx, viewContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		var resolution *facade.ResolutionError
		if errors.As(err, &resolution) && (resolution.Status == "not_ready" || resolution.Status == "unavailable") {
			http.Error(w, "OpenAbstractions logging is unavailable. Saved logs can't be shown right now.", http.StatusServiceUnavailable)
			return
		}
		panelAbsence(w, err)
		return
	}
	transport := binding.Transport()
	transport.Timeout = budget
	views := wire.NewViewReaderClient(transport)
	var page wire.ViewPage
	if follow {
		page, err = views.Observe(selection, cursor, count, wait.Milliseconds())
	} else {
		page, err = views.Read(selection, cursor, count)
	}
	if err != nil {
		panelAbsence(w, err)
		return
	}
	view := logsView{Outcome: page.Outcome.String(), Rows: make([]logsRow, 0, len(page.Rows)), Next: page.Next, Follow: page.Follow, AtEnd: page.AtEnd,
		Gaps: nonNilList(page.Gaps), Refused: nonNilList(page.Refused), CheckedAt: time.Now().Format(time.RFC3339)}
	for _, row := range page.Rows {
		view.Rows = append(view.Rows, logsRowOf(row))
	}
	view.Notice = logsNotice(view.Refused, view.Gaps)
	panelJSON(w, view)
}

func nonNilList(items []string) []string {
	if items == nil {
		return []string{}
	}
	return slices.Clone(items)
}
