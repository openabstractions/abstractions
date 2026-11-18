package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	logging "github.com/openabstractions/abstraction-logging/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// Page bounds the Panel asks for; the contract allows up to 256 records and
// 65,536 encoded bytes.
const (
	logPageRecords = 64
	logPageBytes   = 65536
	logMaxWait     = 25 * time.Second
)

// hopView is one attestation as the page shows it. Standing is what the hop is
// worth once assessed from the history service's own stamp (LOG-I13).
type hopView struct {
	Hop      int    `json:"hop"`
	By       string `json:"by"`
	Role     string `json:"role"`
	Standing string `json:"standing"`
	Verified bool   `json:"verified"`
	Program  string `json:"program,omitempty"`
	Host     string `json:"host,omitempty"`
	User     string `json:"user,omitempty"`
	// AccountName is User (or UID, on a platform with no User) resolved to a
	// display name through accountDisplayName, the same resolution Identity's
	// own runtime sentence uses (task 2026-09-23, ninth first-time visitor,
	// finding 1: the logging service's own stamp named the account by its
	// raw SID directly, never a name a person reads as their own account).
	AccountName string `json:"accountName,omitempty"`
	Exe         string `json:"exe,omitempty"`
	UID         int    `json:"uid"`
	GID         int    `json:"gid"`
	PID         int    `json:"pid"`
}

// logRecordView is one retained record. A sink_gap is the LOG-S13 record a
// handler delivers on recovery, naming how many records it dropped and when.
type logRecordView struct {
	Kind      string            `json:"kind"`
	Time      string            `json:"time"`
	Level     int64             `json:"level"`
	LevelName string            `json:"levelName"`
	Message   string            `json:"message"`
	Job       string            `json:"job,omitempty"`
	Program   string            `json:"program,omitempty"`
	Attrs     map[string]string `json:"attrs,omitempty"`
	Dropped   string            `json:"dropped,omitempty"`
	Since     string            `json:"since,omitempty"`
	Until     string            `json:"until,omitempty"`
	Hops      []hopView         `json:"hops"`
	Author    bool              `json:"author"`
	Disputed  bool              `json:"disputed"`
	// Memory marks a record the runtime held in memory only.
	Memory bool `json:"memory,omitempty"`
}

type logView struct {
	Mode    string          `json:"mode"`
	Outcome string          `json:"outcome"`
	Cursor  string          `json:"cursor"`
	Next    string          `json:"next"`
	AtEnd   bool            `json:"atEnd"`
	Records []logRecordView `json:"records"`
	Hidden  int             `json:"hidden"`
	// MemoryNext continues the memory rings' records; Missed says some left
	// memory before this view read them.
	MemoryNext string         `json:"memoryNext,omitempty"`
	Missed     bool           `json:"missed,omitempty"`
	Sink       panelSinkState `json:"sink"`
	CheckedAt  string         `json:"checkedAt"`
}

type logFilter struct {
	program      string
	level        *int64
	since, until time.Time
}

func (f logFilter) keep(r logRecordView) bool {
	if f.program != "" {
		match := strings.Contains(strings.ToLower(r.Program), f.program)
		for _, h := range r.Hops {
			match = match || strings.Contains(strings.ToLower(h.Program), f.program) || strings.Contains(strings.ToLower(h.Exe), f.program)
		}
		if !match {
			return false
		}
	}
	// A sink-loss gap is never hidden by level: it reports records that are gone.
	if f.level != nil && r.Kind != "sink_gap" && r.Level < *f.level {
		return false
	}
	if !f.since.IsZero() || !f.until.IsZero() {
		at, err := time.Parse(time.RFC3339Nano, r.Time)
		if err != nil || (!f.since.IsZero() && at.Before(f.since)) || (!f.until.IsZero() && at.After(f.until)) {
			return false
		}
	}
	return true
}

// presentRecord converts a retained record. The last hop is the history
// service's own stamp when it asserts verification: the Panel reads history
// only from the service it authenticated, and that service appends a stamp to
// every record it accepts (LOG-I6). The Panel authorises no relay, so an earlier
// hop another receiver asserted stays asserted (LOG-I14).
func presentRecord(value wire.Record) logRecordView {
	view := logRecordView{Kind: "record", Time: value.Time, Level: value.Level, LevelName: slog.Level(value.Level).String(),
		Message: value.Msg, Job: value.Job, Attrs: value.Attrs, Hops: []hopView{}}
	record, err := logstore.DecodeRecord(wire.Encode(&value))
	if err != nil {
		for _, a := range value.Identity {
			view.Hops = append(view.Hops, hopView{Hop: int(a.Hop), By: a.By, Role: "unreadable", Standing: "claimed", UID: -1, GID: -1, PID: -1})
		}
		return view
	}
	var anchor *logstore.Attestation
	if n := len(record.Identity); n > 0 && record.Identity[n-1].Verified && record.Identity[n-1].By != logstore.BySelf {
		anchor = &record.Identity[n-1]
	}
	provenance := logstore.Assess(record, anchor, logstore.Policy{})
	for k, a := range record.Identity {
		role := "relay"
		switch {
		case k == 0 && a.By == logstore.BySelf:
			role, view.Program = "writer claim", a.Program
		case k == 0 && a.By == logstore.ByUnclaimed:
			role = "no writer claim"
		case k == 0:
			role = "writer"
		case k == 1:
			role = "writer"
		}
		account := a.User
		if account == "" {
			account = itoa(a.UID)
		}
		view.Hops = append(view.Hops, hopView{Hop: k, By: a.By, Role: role, Standing: provenance.Standing[k].String(), Verified: a.Verified,
			Program: a.Program, Host: a.Host, User: a.User, AccountName: accountDisplayName(account), Exe: a.Exe, UID: a.UID, GID: a.GID, PID: a.PID})
	}
	_, view.Author = provenance.Author()
	view.Disputed = provenance.Disputed()
	if value.Level == wire.LevelWarn && value.Msg == logging.GapMessage {
		dropped, since, until := value.Attrs["dropped"], value.Attrs["since"], value.Attrs["until"]
		if _, err := strconv.ParseUint(dropped, 10, 64); err == nil && since != "" && until != "" {
			view.Kind, view.Dropped, view.Since, view.Until = "sink_gap", dropped, since, until
		}
	}
	return view
}

func parseLogFilter(r *http.Request) (logFilter, error) {
	q := r.URL.Query()
	f := logFilter{program: strings.ToLower(strings.TrimSpace(q.Get("program")))}
	if len(f.program) > 256 || !utf8.ValidString(f.program) {
		return f, errors.New("invalid program filter")
	}
	if level := q.Get("level"); level != "" {
		n, err := strconv.ParseInt(level, 10, 64)
		if err != nil || n < -100 || n > 100 {
			return f, errors.New("invalid level filter")
		}
		f.level = &n
	}
	for _, item := range []struct {
		name string
		at   *time.Time
	}{{"since", &f.since}, {"until", &f.until}} {
		if text := q.Get(item.name); text != "" {
			at, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return f, errors.New("invalid " + item.name + " filter: RFC 3339 required")
			}
			*item.at = at
		}
	}
	return f, nil
}

// failureText names a logging service refusal by its code before its message.
func failureText(err error) string {
	var service *wire.ServiceError
	if errors.As(err, &service) && service.Message != "" {
		return string(service.Code) + ": " + service.Message
	}
	return err.Error()
}

// panelAbsence reports a failed resolution or call. An absent runtime says so
// in words before the resolution error.
func panelAbsence(w http.ResponseWriter, err error) {
	var resolution *client.ResolutionError
	if errors.As(err, &resolution) && resolution.Status == client.RuntimeUnavailable {
		http.Error(w, "The runtime is absent: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	http.Error(w, failureText(err), http.StatusServiceUnavailable)
}

// logging reads retained history through abstraction.logging/reader@1, or with
// follow=1 waits for later records through abstraction.logging/observer@1.
// Records applications' stores kept in memory only come from reader@2
// ReadMemory with their own continuation, memory (logging_memory.go). The
// cursor is the service's opaque continuation; a gap is returned as its outcome
// and never restarted here. Filters narrow the bounded page after it is read.
func (p *servicePanel) logging(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", 405)
		return
	}
	q := r.URL.Query()
	cursor := q.Get("cursor")
	if len(cursor) > 512 || !utf8.ValidString(cursor) {
		http.Error(w, "invalid history cursor", 400)
		return
	}
	memoryCursor := q.Get("memory")
	if len(memoryCursor) > maxPanelMemoryCursor || !utf8.ValidString(memoryCursor) {
		http.Error(w, "invalid memory cursor", 400)
		return
	}
	filter, err := parseLogFilter(r)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	follow := q.Get("follow") == "1"
	wait := 10 * time.Second
	if text := q.Get("wait"); text != "" {
		ms, err := strconv.ParseInt(text, 10, 64)
		if err != nil || ms < 0 || time.Duration(ms)*time.Millisecond > logMaxWait {
			http.Error(w, "invalid wait: 0 to 25000 milliseconds", 400)
			return
		}
		wait = time.Duration(ms) * time.Millisecond
	}
	// count lets the Panel's own quick choice (50, 200 or 1000 records) ask
	// for more than logPageRecords' own default page, on arrival and on
	// every later read (task 2026-09-23, eleventh first-time visitor,
	// requirement 2). A caller naming none still gets that default.
	count := int64(logPageRecords)
	if text := q.Get("count"); text != "" {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil || n < 1 || n > 2000 {
			http.Error(w, "invalid count: 1 to 2000", 400)
			return
		}
		count = n
	}
	view := logView{Mode: "read", Cursor: cursor, Records: []logRecordView{}}
	var page wire.Page
	half := memoryHalf{next: memoryCursor, atEnd: true}
	if follow {
		view.Mode = "follow"
		ctx, cancel := context.WithTimeout(r.Context(), wait+5*time.Second)
		defer cancel()
		observer, err := panelMachine().ResolveLoggingObserver(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			panelAbsence(w, err)
			return
		}
		memory, memoryErr := panelLogMemory(ctx)
		if memoryErr != nil {
			memory = nil
		}
		page, half, err = followPanelLogs(ctx, func(ctx context.Context) (wire.Page, error) {
			return observer.WithContext(ctx).Observe(cursor, count, logPageBytes, wait.Milliseconds())
		}, cursor, memory, memoryCursor, count, wait)
		if err != nil {
			panelAbsence(w, err)
			return
		}
	} else {
		ctx, cancel := panelCall(r)
		defer cancel()
		reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			panelAbsence(w, err)
			return
		}
		page, err = reader.WithContext(ctx).Read(cursor, count, logPageBytes)
		if err != nil {
			panelAbsence(w, err)
			return
		}
		// Memory-only records follow once retained history is read to its end.
		if page.Outcome == wire.PageOutcomePage && page.AtEnd {
			if memory, err := panelLogMemory(ctx); err == nil {
				half = readPanelMemory(ctx, memory, memoryCursor, count, 0)
			}
		}
	}
	view.Outcome, view.Next, view.AtEnd = page.Outcome.String(), page.Next, page.AtEnd && half.atEnd
	for _, record := range page.Records {
		presented := presentRecord(record)
		if filter.keep(presented) {
			view.Records = append(view.Records, presented)
		} else {
			view.Hidden++
		}
	}
	if page.Outcome == wire.PageOutcomePage {
		mergeMemoryRecords(&view, half, filter)
	}
	view.Sink = p.log.state()
	view.CheckedAt = time.Now().Format(time.RFC3339)
	panelJSON(w, view)
}
