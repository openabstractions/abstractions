package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"time"
)

// A Not now is kept in connections.json beside the app's connection mark.
// Only Turn on removes it, so a new registration of the app, with any
// manifest, raises no question.

type notNowEntry struct {
	Program  string    `json:"program"`
	Question string    `json:"question"`
	At       time.Time `json:"at"`
}

func (d *applicationDirectory) readNotNow(ctx context.Context) map[string]notNowEntry {
	out := map[string]notNowEntry{}
	records, kept := d.readConnectionsKept(ctx)
	for name, r := range records {
		if r.NotNow != nil {
			out[name] = *r.NotNow
		}
	}
	// A record that cannot be read holds as Not now only when it readably
	// carries one. Any other reads as not connected, and the app's next
	// registration asks its question.
	for name, entry := range kept {
		fields := map[string]json.RawMessage{}
		if json.Unmarshal(entry, &fields) == nil && len(fields["not_now"]) > 0 && string(fields["not_now"]) != "null" {
			slog.Warn("applications: a damaged connection record holds as Not now", "app", name)
			out[name] = notNowEntry{}
		}
	}
	return out
}

// rememberNotNow records the person's Not now about name's program.
func (d *applicationDirectory) rememberNotNow(ctx context.Context, name, program, question string, at time.Time) {
	entry := notNowEntry{Program: program, Question: question, At: at.UTC()}
	if err := d.setConnectionMark(ctx, name, nil, &entry); err != nil {
		slog.Warn("applications: Not now not recorded; the app asks again at its next registration", "app", name, "error", err)
	}
}

// notNowFor is the Not now that holds for name or its program, whatever
// the registration's revision.
func (d *applicationDirectory) notNowFor(ctx context.Context, name, program string) (notNowEntry, bool) {
	for held, e := range d.readNotNow(ctx) {
		if held == name || program != "" && oasetup.SamePrograms(e.Program, program) {
			return e, true
		}
	}
	return notNowEntry{}, false
}

// forgetNotNow removes the Not now of name and of program: the person's
// Turn on.
func (d *applicationDirectory) forgetNotNow(ctx context.Context, name, program string) {
	err := d.clearConnectionMarks(ctx, nil, func(held string, r *connectionRecord) bool {
		// Turn on also clears an unreadable record of its own app, which
		// reads as Not now.
		if held != name && (r.NotNow == nil || program == "" || !oasetup.SamePrograms(r.NotNow.Program, program)) {
			return false
		}
		r.NotNow = nil
		return true
	})
	if err != nil {
		slog.Warn("applications: Not now not cleared", "app", name, "error", err)
	}
}

// forgetNotNowOfApp is Turn on's removal of every Not now that holds for
// app: its own name and registered program, and each program registration
// that serves it.
func (d *applicationDirectory) forgetNotNowOfApp(ctx context.Context, app string) {
	d.forgetNotNow(ctx, app, d.registeredPrograms(ctx)[app])
	if !d.lockRead(ctx) {
		return
	}
	var keys []string
	if d.v3 != nil {
		for key, r := range d.v3.programs {
			for _, a := range r.Spec.Applications {
				if a.Name == app {
					keys = append(keys, key)
				}
			}
		}
	}
	d.mu.RUnlock()
	for _, key := range keys {
		d.forgetNotNow(ctx, selfRegisteredProgramName(key), key)
	}
}
