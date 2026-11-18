package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-logging/go/logview"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// The plain `openabstractions logs` reads the unified view,
// abstraction.logging/view@1 (architect ruling C3 of 2026-11-23, LOG-V1 to
// LOG-V4): OA records and this platform's native logs merged by time, each
// row decided under its own right by the logging service.

const (
	// logsViewRows is one view page; the service allows 1..256.
	logsViewRows = 256
	// logsViewWait is one Observe's wait; the service allows up to 30 s.
	logsViewWait = 25 * time.Second
)

// logsViewRequest is the view a logs command reads, and how it prints.
type logsViewRequest struct {
	selection wire.ViewSelection
	// filter applies --tag and --contract to the rows the service returns.
	filter logview.RecordFilter
	follow bool
	asJSON bool
	// ask returns errLogsNotPermitted, with nothing said, when the first
	// page refuses the one program the selection names.
	ask bool
}

// logsViewLevel reads --level: a level word or an integer.
func logsViewLevel(text string) (*int64, error) {
	if text == "" {
		return nil, nil
	}
	words := map[string]int64{"debug": int64(logstore.LevelDebug), "info": int64(logstore.LevelInfo), "warn": int64(logstore.LevelWarn), "error": int64(logstore.LevelError)}
	if level, ok := words[strings.ToLower(text)]; ok {
		return &level, nil
	}
	level, err := strconv.ParseInt(text, 10, 64)
	if err != nil || level < -100 || level > 100 {
		return nil, errors.New("--level takes debug, info, warn, error or an integer")
	}
	return &level, nil
}

// logsViewSelection builds the selection: program, when set, narrows OA
// records to that program; sources names native sources, and "oa" among
// them includes OA records. With no source, a program reads its own records
// and no program reads every program the caller may read with this
// platform's native logs.
func logsViewSelection(program string, sources []string, level, text, since, until string, now time.Time) (wire.ViewSelection, error) {
	selection := wire.ViewSelection{Programs: []string{}, Sources: []string{}, IncludeOA: true}
	if program != "" {
		selection.Programs = []string{program}
	}
	if len(sources) > 0 {
		selection.IncludeOA = program != ""
		for _, source := range sources {
			if source == "oa" {
				selection.IncludeOA = true
				continue
			}
			selection.Sources = append(selection.Sources, source)
		}
	} else if program == "" {
		selection.Sources = platformLogSources()
	}
	if len(selection.Sources) > 8 {
		return selection, errors.New("name at most 8 sources")
	}
	minimum, err := logsViewLevel(level)
	if err != nil {
		return selection, err
	}
	selection.MinLevel = minimum
	if text != "" {
		if utf8Len := len([]rune(text)); utf8Len > 256 {
			return selection, errors.New("--text takes at most 256 characters")
		}
		selection.Text = text
	}
	from := now.Add(-time.Hour)
	if since != "" {
		if from, err = time.Parse(time.RFC3339Nano, since); err != nil {
			return selection, errors.New("--since takes an RFC 3339 time")
		}
	}
	selection.Since = from.UTC().Format(time.RFC3339Nano)
	if until != "" {
		to, err := time.Parse(time.RFC3339Nano, until)
		if err != nil {
			return selection, errors.New("--until takes an RFC 3339 time")
		}
		if !from.Before(to) {
			return selection, errors.New("--since must come before --until")
		}
		selection.Until = to.UTC().Format(time.RFC3339Nano)
	}
	return selection, nil
}

// logsViewReader is the view@1 client the command reads.
type logsViewReader interface {
	Read(wire.ViewSelection, string, int64) (wire.ViewPage, error)
	Observe(wire.ViewSelection, string, int64, int64) (wire.ViewPage, error)
}

// resolveLogsView resolves view@1 on the runtime; its transport outlives one
// Observe's wait.
func resolveLogsView(ctx context.Context, machine *client.Machine) (logsViewReader, error) {
	binding, err := machine.ResolveService(ctx, "abstraction.logging/view@1", client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	transport := binding.Transport()
	transport.Timeout = logsViewWait + 10*time.Second
	return wire.NewViewReaderClient(transport), nil
}

// readLogsView prints the view: newest first from the window's end to its
// start, or, following, every later row oldest first as it arrives. A
// refusal or gap is said once on diagnostics.
func readLogsView(ctx context.Context, views logsViewReader, request logsViewRequest, output, diagnostics io.Writer) error {
	said := map[string]bool{}
	cursor := ""
	printed, refused := 0, false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var page wire.ViewPage
		var err error
		if request.follow {
			// The wait ends with the command's own deadline.
			wait := logsViewWait
			if deadline, ok := ctx.Deadline(); ok {
				wait = max(0, min(wait, time.Until(deadline)))
			}
			page, err = views.Observe(request.selection, cursor, logsViewRows, wait.Milliseconds())
		} else {
			page, err = views.Read(request.selection, cursor, logsViewRows)
		}
		if err != nil {
			return fmt.Errorf("logs: %w", err)
		}
		if page.Outcome != wire.ViewOutcomePage {
			message := "logs: the logging service answered " + page.Outcome.String()
			if page.Outcome == wire.ViewOutcomeInvalid {
				message = "logs: the logging service refused this selection"
			}
			fmt.Fprintln(diagnostics, message)
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: errors.New(message)}
		}
		if request.ask && cursor == "" && len(request.selection.Programs) == 1 && slices.Contains(page.Refused, request.selection.Programs[0]) {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: errLogsNotPermitted}
		}
		refused = refused || len(page.Refused) > 0
		if notice := logsViewNotice(page.Refused, page.Gaps); notice != "" && !said[notice] {
			said[notice] = true
			fmt.Fprintln(diagnostics, notice)
		}
		for _, row := range page.Rows {
			if !request.filter.Keep(row.Record, "") {
				continue
			}
			if err := printViewRow(row, output, request.asJSON); err != nil {
				return err
			}
			printed++
		}
		if request.follow {
			cursor = page.Follow
			continue
		}
		if page.AtEnd || page.Next == "" {
			if printed == 0 && refused {
				fmt.Fprintln(diagnostics, "The sources you may read have no rows in this window.")
			}
			return nil
		}
		cursor = page.Next
	}
}

// logsViewNotice names the refused programs and sources and the sources that
// may have lost rows, in one line. Rows from every other source are shown.
func logsViewNotice(refused, gaps []string) string {
	var parts []string
	if len(refused) > 0 {
		parts = append(parts, "Showing every other source. Not permitted to read: "+strings.Join(refused, ", ")+". "+strings.TrimSuffix(strings.Replace(logview.NeedsPersonsAnswer, "Permission refused: this", "This", 1), "."))
	}
	if len(gaps) > 0 {
		parts = append(parts, "Rows may be missing from: "+strings.Join(gaps, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ". ") + "."
}

// viewLevelWord is a row's level as a word.
func viewLevelWord(level int64) string {
	switch {
	case level >= wire.CrashLevel:
		return "CRASH"
	case level >= int64(logstore.LevelError):
		return "ERROR"
	case level >= int64(logstore.LevelWarn):
		return "WARN"
	case level >= int64(logstore.LevelInfo):
		return "INFO"
	}
	return "DEBUG"
}

// printViewRow prints one row: its generated JSON on one line, or its time,
// level, writer and message with a crash's kind and an error-context mark.
func printViewRow(row wire.ViewRow, output io.Writer, asJSON bool) error {
	row.Record = publicRecord(row.Record)
	if asJSON {
		var line bytes.Buffer
		if err := json.Compact(&line, wire.EncodeViewRow(&row)); err != nil {
			return err
		}
		line.WriteByte('\n')
		_, err := output.Write(line.Bytes())
		return err
	}
	who := row.Source
	if row.Source == "oa" {
		who = "oa"
		if row.Program != "" {
			who = strings.TrimSuffix(filepath.Base(row.Program), filepath.Ext(row.Program))
		}
	} else if row.Producer != nil && row.Producer.Provider != "" {
		who = row.Source + " " + row.Producer.Provider
	}
	line := fmt.Sprintf("%s %-5s %s: %s", row.Record.Time, viewLevelWord(row.Record.Level), who, row.Record.Msg)
	if row.Record.Msg == "crash" && row.Record.Level >= wire.CrashLevel {
		line += " [crash " + strings.TrimSpace(row.Record.Attrs["crash.kind"]+" "+row.Record.Attrs["crash.value"]) + "]"
	}
	keys := make([]string, 0, len(row.Record.Attrs))
	for key := range row.Record.Attrs {
		if key != logstore.AttrContext && !strings.HasPrefix(key, "crash.") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := row.Record.Attrs[key]
		if value == "" || strings.ContainsAny(value, " =\"\t\r\n") {
			value = strconv.Quote(value)
		}
		line += " " + key + "=" + value
	}
	switch mark := row.Record.Attrs[logstore.AttrContext]; mark {
	case "before_error":
		line += " [before an error]"
	case "after_error":
		line += " [after an error]"
	case "context_other":
		line += " [near an error]"
	}
	_, err := fmt.Fprintln(output, line)
	return err
}
