package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Activity timeline's installer requests: what an installer's or
// uninstaller's run did without asking (application_native.go), such as an
// app removed by its uninstaller or one refused for a reserved title.
// The Panel owns this record; it keeps the latest applicationActivityLimit
// lines in one small file.

// applicationActivity is one line: the app's title and program, what its
// installer asked and what happened.
type applicationActivity struct {
	At      int64  `json:"at"`
	App     string `json:"app"`
	Program string `json:"program,omitempty"`
	What    string `json:"what"`
	Outcome string `json:"outcome"`
	// EventKey suppresses a repeat of the same background Activity event.
	EventKey string `json:"event_key,omitempty"`
}

// applicationActivityLog is the Panel's record of installer requests.
type applicationActivityLog struct {
	// path is the record's file; "" is this account's
	// (<setup home>/application-activity.json).
	path string
	// now stamps a line; nil is time.Now.
	now func() time.Time
}

const (
	applicationActivityLimit = 64
	applicationActivityBytes = 64 << 10
)

func (l *applicationActivityLog) file() (string, error) {
	if l.path != "" {
		return l.path, nil
	}
	home, err := setup.CurrentHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home.Config, "application-activity.json"), nil
}

func (l *applicationActivityLog) timestamp() int64 {
	if l.now != nil {
		return l.now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// add appends one line, keeping the latest applicationActivityLimit. A
// record that cannot be written is logged; the request's outcome stands.
func (l *applicationActivityLog) add(line applicationActivity) {
	if _, err := l.append(context.Background(), line); err != nil {
		slog.Warn("the Activity line could not be recorded: {cause}", "component", "apps", "cause", err)
	}
}

// append reports whether an event was added. When a previously retained
// EventKey is replayed, both the original line and its timestamp stay put.
func (l *applicationActivityLog) append(ctx context.Context, line applicationActivity) (bool, error) {
	if line.At == 0 {
		line.At = l.timestamp()
	}
	written := false
	path, err := l.file()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = cas.ChangeLimitContext(ctx, path, applicationActivityBytes, func(current []byte) ([]byte, error) {
			written = false
			var lines []applicationActivity
			if json.Unmarshal(current, &lines) != nil {
				lines = nil
			}
			if line.EventKey != "" {
				for _, previous := range lines {
					if previous.EventKey == line.EventKey {
						return current, nil
					}
				}
			}
			lines = append(lines, line)
			for len(lines) > applicationActivityLimit {
				lines = lines[1:]
			}
			raw, err := json.Marshal(lines)
			for err == nil && len(raw) > applicationActivityBytes && len(lines) > 1 {
				lines = lines[1:]
				raw, err = json.Marshal(lines)
			}
			written = err == nil
			return raw, err
		})
	}
	if err == nil && written {
		panelChanges.bump()
	}
	return written, err
}

// lines reads the record; a missing or unreadable one lists nothing.
func (l *applicationActivityLog) lines() []applicationActivity {
	path, err := l.file()
	if err != nil {
		return nil
	}
	raw, err := cas.ReadLimit(path, applicationActivityBytes)
	if err != nil {
		return nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var lines []applicationActivity
	if json.Unmarshal(raw, &lines) == nil {
		return lines
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		slog.Warn("application activity record is unreadable, showing none: {raw}", "component", "activity", "raw", raw)
		return nil
	}
	lines = nil
	for _, entry := range entries {
		var line applicationActivity
		if err := json.Unmarshal(entry, &line); err != nil {
			slog.Warn("one application activity line is damaged and left out: {cause}", "component", "activity", "cause", err)
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// activityAppRequests is the timeline's read of the installer requests, one
// complete page, newest first.
func (p *servicePanel) activityAppRequests(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	out := activityPage{Outcome: "page", Events: []activityEvent{}, Complete: true}
	lines := p.appActivity.lines()
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		event := activityEvent{At: line.At, App: line.App, Program: line.Program, What: line.What, Result: line.Outcome}
		out.Events = append(out.Events, event)
	}
	w.Header().Set("Cache-Control", "no-store")
	panelJSON(w, out)
}
