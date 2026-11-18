package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Activity page follows its sections through one long-poll to this
// Panel, /activity/changes (architect ruling 2026-11-27, item 2). The Panel
// server waits on each source's own wait at once and answers which sections
// changed; the page then reads those sections through their routes. Every
// source has a wait, and the server polls nothing:
//
//   - requests: inference operator@1 ObserveOperator (INF-P6);
//   - answers: asks operator@1 Observe (ASK-O18);
//   - notifications: notification-operator@1 Observe (ASK-O18);
//   - starts: applications Observe, answered when the set of present apps
//     changes, which is when the directory records a start;
//   - grants: rights operator@1 ObservePolicy (RIGHTS-O16);
//   - app-requests: the local Activity record written by Panel and Presenter;
//   - messages, elevated and memory: logging observer@2 Observe on the
//     runtime's records, answered only for records those sections show;
//   - exits: logging observer@2 Observe on each enrolled agent's records;
//   - account and storage: job operator@1 ObserveAccountInventory (JOB-N4);
//   - inventory: job inventory@1 ObserveInventory (JOB-N4).
//
// The page holds the answer's after token and sends it back; the token keeps
// one cursor per source. A source that refuses is read once and is waited on
// again when the page starts over with an empty after. A source that failed
// or was unavailable is asked again on the first long-poll at least
// activityRetry after it failed; another failure is quiet, and a recovery
// names its sections.

// activityChangesWait is the page's long-poll; activityChangesSettle gathers
// the sources one change wakes together into one answer.
const (
	activityChangesWait   = 25 * time.Second
	activityChangesSettle = 50 * time.Millisecond
	// activityOff marks a refused source in the token; activityOff followed
	// by a Unix millisecond time marks a source that failed then.
	activityOff = "-"
	// activityRetry is how long a failed source rests before it is asked
	// again.
	activityRetry = 30 * time.Second
)

// activityAnswer is one source's wait: its next cursor and the sections that
// changed, none when the wait ended unchanged. off marks a source that
// refused or failed, and retry one that failed and is asked again after
// activityRetry.
type activityAnswer struct {
	next    string
	changed []string
	off     bool
	retry   bool
}

// activityRefusal is the answer of a source that answered outcome: forbidden
// and not_permitted stand until the follow starts over, and anything else is
// asked again.
func activityRefusal(outcome string) activityAnswer {
	return activityAnswer{off: true, retry: outcome != "forbidden" && outcome != "not_permitted"}
}

// activityFailed is the answer of a source whose call failed.
var activityFailed = activityAnswer{off: true, retry: true}

// activitySource is one wait behind /activity/changes. observe answers at
// once for an empty cursor, with every one of its sections changed.
type activitySource struct {
	name     string
	sections []string
	observe  func(ctx context.Context, cursor string, wait time.Duration) activityAnswer
}

// activityChangesReply is the page's answer.
type activityChangesReply struct {
	Sections []string `json:"sections"`
	After    string   `json:"after"`
}

// activityChangeSources are the sources of one long-poll. Tests replace it.
var activityChangeSources = func(ctx context.Context, p *servicePanel, agent string) []activitySource {
	sources := []activitySource{
		inferenceActivitySource(),
		answersActivitySource(),
		notificationsActivitySource(),
		startsActivitySource(),
		grantsActivitySource(),
		appRequestsActivitySource(p.appActivity),
		accountActivitySource(),
		inventoryActivitySource(p),
	}
	sources = append(sources, runtimeLogActivitySources(ctx)...)
	return append(sources, agentExitActivitySources(ctx, agent)...)
}

// activityChanges answers POST {after, wait_ms} with the sections that
// changed after the token, and the token to send next.
func (p *servicePanel) activityChanges(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request struct {
		After  string `json:"after"`
		WaitMS int64  `json:"wait_ms"`
		// Agent is the selected background-run source or "all".
		Agent string `json:"agent"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil || request.WaitMS < 0 || request.WaitMS > 30000 {
		http.Error(w, "invalid activity follow", http.StatusBadRequest)
		return
	}
	wait := time.Duration(request.WaitMS) * time.Millisecond
	ctx, cancel := context.WithTimeout(r.Context(), wait+5*time.Second)
	defer cancel()
	reply := followActivity(ctx, activityChangeSources(ctx, p, request.Agent), decodeActivityToken(request.After), wait)
	if r.Context().Err() == nil {
		w.Header().Set("Cache-Control", "no-store")
		panelJSON(w, reply)
	}
}

// followActivity runs one long-poll. With no cursors it reads every source's
// current cursor at once and names every section. Otherwise it waits on
// every live source, and after the first change gives the others a settle
// window before it ends their waits; an ended wait keeps its cursor.
func followActivity(ctx context.Context, sources []activitySource, after map[string]string, wait time.Duration) activityChangesReply {
	next := map[string]string{}
	changed := map[string]bool{}
	start := after == nil
	type result struct {
		source activitySource
		answer activityAnswer
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan result, len(sources))
	live := 0
	// failed are the sources whose last call failed; a failure again is
	// quiet.
	failed := map[string]bool{}
	now := time.Now()
	for _, s := range sources {
		cursor, known := after[s.name]
		if cursor == activityOff {
			next[s.name] = activityOff
			continue
		}
		budget := wait
		if rest, off := strings.CutPrefix(cursor, activityOff); off {
			at, err := strconv.ParseInt(rest, 10, 64)
			if err == nil && now.Sub(time.UnixMilli(at)) < activityRetry {
				next[s.name] = cursor
				continue
			}
			failed[s.name] = true
			known = false
		}
		if start || !known {
			cursor, budget = "", 0
		}
		live++
		go func() { results <- result{s, s.observe(waitCtx, cursor, budget)} }()
	}
	var settle <-chan time.Time
	var idle <-chan time.Time
	if live == 0 {
		// Nothing to wait on: hold the poll for its wait, so a page whose
		// sources all refused asks again at the long-poll's pace.
		t := time.NewTimer(wait)
		defer t.Stop()
		idle = t.C
	}
	for live > 0 {
		select {
		case got := <-results:
			live--
			a := got.answer
			quiet := a.off && failed[got.source.name]
			switch {
			case a.off:
				next[got.source.name] = activityOff
				if a.retry {
					next[got.source.name] = activityOff + strconv.FormatInt(time.Now().UnixMilli(), 10)
				}
				if !quiet {
					for _, section := range got.source.sections {
						changed[section] = true
					}
				}
			default:
				next[got.source.name] = a.next
				for _, section := range a.changed {
					changed[section] = true
				}
			}
			if (a.off && !quiet || len(a.changed) > 0) && settle == nil && !start {
				t := time.NewTimer(activityChangesSettle)
				defer t.Stop()
				settle = t.C
			}
		case <-settle:
			stop()
			settle = nil
		case <-ctx.Done():
			stop()
		}
	}
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
		}
	}
	for _, s := range sources {
		if _, ok := next[s.name]; !ok {
			// The wait ended without an answer; its cursor stands.
			if cursor, known := after[s.name]; known {
				next[s.name] = cursor
			}
		}
	}
	sections := make([]string, 0, len(changed))
	for section := range changed {
		sections = append(sections, section)
	}
	sort.Strings(sections)
	return activityChangesReply{Sections: sections, After: encodeActivityToken(next)}
}

// encodeActivityToken and decodeActivityToken carry the per-source cursors
// through the page. A token that does not decode starts over.
func encodeActivityToken(cursors map[string]string) string {
	data, _ := json.Marshal(cursors)
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeActivityToken(token string) map[string]string {
	if token == "" {
		return nil
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil
	}
	var cursors map[string]string
	if json.Unmarshal(data, &cursors) != nil || cursors == nil {
		return nil
	}
	return cursors
}

// activityWaitContext bounds one call to its wait plus the ordinary budget.
func activityWaitContext(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, wait+5*time.Second)
}

// signalActivitySource is a source whose wait answers an outcome word and a
// cursor, the shared shape of ObservePolicy and the observes of ruling
// 2026-11-27: changed, unchanged, gap, or a refusal.
func signalActivitySource(name string, sections []string, observe func(ctx context.Context, after string, waitMS int64) (outcome, next string, err error)) activitySource {
	s := activitySource{name: name, sections: sections}
	s.observe = func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		for range 2 {
			call, cancel := activityWaitContext(ctx, wait)
			outcome, next, err := observe(call, cursor, wait.Milliseconds())
			cancel()
			switch {
			case ctx.Err() != nil:
				return activityAnswer{next: cursor}
			case err != nil:
				return activityFailed
			case outcome == "gap":
				cursor, wait = "", 0
				continue
			case outcome == "changed":
				return activityAnswer{next: next, changed: sections}
			case outcome == "unchanged":
				return activityAnswer{next: next}
			}
			return activityRefusal(outcome)
		}
		return activityFailed
	}
	return s
}

func inferenceActivitySource() activitySource {
	return inferenceOperatorSource("requests", []string{"requests"})
}

// inferenceOperatorSource waits on inference operator@1 ObserveOperator,
// which invalidates Hosts, Keys, Requests, Gateway and the standard-port read together.
func inferenceOperatorSource(name string, sections []string) activitySource {
	return signalActivitySource(name, sections, func(ctx context.Context, after string, waitMS int64) (string, string, error) {
		operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", "", err
		}
		o, err := operator.WithContext(ctx).ObserveOperator(after, waitMS)
		return o.Outcome.String(), o.Next, err
	})
}

func grantsActivitySource() activitySource {
	return signalActivitySource("grants", []string{"grants"}, func(ctx context.Context, after string, waitMS int64) (string, string, error) {
		operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", "", err
		}
		o, err := operator.ObservePolicyContext(ctx, after, waitMS)
		return o.Outcome.String(), o.Next, err
	})
}

func accountActivitySource() activitySource {
	return signalActivitySource("account", []string{"account", "storage"}, func(ctx context.Context, after string, waitMS int64) (string, string, error) {
		operator, err := panelMachine().ResolveJobOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", "", err
		}
		o, err := operator.WithContext(ctx).ObserveAccountInventory(after, waitMS)
		return o.Outcome.String(), o.Next, err
	})
}

func inventoryActivitySource(p *servicePanel) activitySource {
	return signalActivitySource("inventory", []string{"inventory"}, func(ctx context.Context, after string, waitMS int64) (string, string, error) {
		_, inventory, _, err := p.binding(ctx)
		if err != nil {
			return "", "", err
		}
		o, err := inventory.WithContext(ctx).ObserveInventory(after, waitMS)
		return o.Outcome.String(), o.Next, err
	})
}

// changeFeedActivitySource is a source whose wait answers the changes after
// a cursor, as the asks operators do: changed when the page holds any.
func changeFeedActivitySource(name string, observe func(ctx context.Context, cursor string, waitMS int64) (outcome string, changes int, next string, err error)) activitySource {
	sections := []string{name}
	s := activitySource{name: name, sections: sections}
	s.observe = func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		for range 2 {
			call, cancel := activityWaitContext(ctx, wait)
			outcome, changes, next, err := observe(call, cursor, wait.Milliseconds())
			cancel()
			switch {
			case ctx.Err() != nil:
				return activityAnswer{next: cursor}
			case err != nil:
				return activityFailed
			case outcome == "gap":
				cursor, wait = "", 0
				continue
			case outcome != "page":
				return activityRefusal(outcome)
			case cursor == "" || changes > 0:
				return activityAnswer{next: next, changed: sections}
			}
			return activityAnswer{next: next}
		}
		return activityFailed
	}
	return s
}

func answersActivitySource() activitySource {
	return changeFeedActivitySource("answers", func(ctx context.Context, cursor string, waitMS int64) (string, int, string, error) {
		operator, err := panelMachine().ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", 0, "", err
		}
		page, err := operator.ObserveContext(ctx, cursor, waitMS)
		return page.Outcome.String(), len(page.Changes), page.Next, err
	})
}

func notificationsActivitySource() activitySource {
	return changeFeedActivitySource("notifications", func(ctx context.Context, cursor string, waitMS int64) (string, int, string, error) {
		operator, err := panelMachine().ResolveAsksNotificationOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", 0, "", err
		}
		page, err := operator.WithContext(ctx).Observe(cursor, waitMS)
		return page.Outcome.String(), len(page.Records) + len(page.Removed), page.Next, err
	})
}

// startsActivitySource follows the start log through the application
// directory's Observe. The directory records a start when an app with no
// live instance announces one, so the starts section changes exactly when
// the set of present apps does; a lease renewal moves the directory's cursor
// and leaves that set, and the page, alone. Its cursor is the directory's
// cursor and the set's digest.
func startsActivitySource() activitySource {
	sections := []string{"starts"}
	return activitySource{name: "starts", sections: sections, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		directoryCursor, present, _ := strings.Cut(cursor, " ")
		deadline := time.Now().Add(wait)
		for {
			remaining := max(time.Until(deadline), 0)
			call, cancel := activityWaitContext(ctx, remaining)
			apps, err := panelMachine().ResolveApplicationsV2(call, facade.Requirements{Scope: facade.ScopeLocal})
			var page fwire.ApplicationPage
			if err == nil {
				page, err = apps.WithContext(call).Observe(directoryCursor, remaining.Milliseconds())
			}
			cancel()
			if ctx.Err() != nil {
				return activityAnswer{next: cursor}
			}
			if err != nil {
				return activityFailed
			}
			if page.Outcome != fwire.ApplicationOutcomePage && page.Outcome != fwire.ApplicationOutcomeStale {
				return activityRefusal(page.Outcome.String())
			}
			digest := presentApps(page)
			next := page.Cursor + " " + digest
			if cursor == "" || digest != present || page.Outcome == fwire.ApplicationOutcomeStale {
				return activityAnswer{next: next, changed: sections}
			}
			if page.Cursor == directoryCursor || time.Until(deadline) <= 0 {
				return activityAnswer{next: next}
			}
			directoryCursor = page.Cursor
		}
	}}
}

// presentApps digests the names of the apps with a live instance.
func presentApps(page fwire.ApplicationPage) string {
	names := []string{}
	for _, entry := range page.Applications {
		if len(entry.Instances) > 0 {
			names = append(names, entry.Descriptor.Name)
		}
	}
	sort.Strings(names)
	data, _ := json.Marshal(names)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// logActivitySource waits on logging observer@2 for one program's records
// and answers the sections the new records show. classify names the
// sections of one record; a record no section shows moves the cursor
// without an answer.
func logActivitySource(name string, sections []string, target logwire.ApplicationLogTarget, classify func(logwire.Record) []string) activitySource {
	return activitySource{name: name, sections: sections, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		deadline := time.Now().Add(wait)
		restarted := false
		for {
			remaining := max(time.Until(deadline), 0)
			from := cursor
			if from == "" {
				// The current end, with no records: the follow starts there.
				from, remaining = "end", 0
			}
			call, cancel := activityWaitContext(ctx, remaining)
			observer, err := panelMachine().ResolveLoggingObserverV2(call, facade.Requirements{Scope: facade.ScopeLocal})
			var page logwire.ApplicationLogPage
			if err == nil {
				page, err = observer.WithContext(call).Observe(target, from, 256, 65536, remaining.Milliseconds())
			}
			cancel()
			if ctx.Err() != nil {
				return activityAnswer{next: cursor}
			}
			if err == nil && page.Outcome == logwire.HistoryPageOutcomeGap && !restarted {
				cursor, restarted = "", true
				continue
			}
			if err != nil {
				return activityFailed
			}
			if page.Outcome != logwire.HistoryPageOutcomePage {
				return activityRefusal(page.Outcome.String())
			}
			if cursor == "" || restarted {
				return activityAnswer{next: page.Next, changed: sections}
			}
			hit := map[string]bool{}
			for _, record := range page.Records {
				for _, section := range classify(record) {
					hit[section] = true
				}
			}
			moved := page.Next != "" && page.Next != cursor
			if moved {
				cursor = page.Next
			}
			if len(hit) > 0 {
				changed := make([]string, 0, len(hit))
				for _, section := range sections {
					if hit[section] {
						changed = append(changed, section)
					}
				}
				return activityAnswer{next: cursor, changed: changed}
			}
			if !moved || time.Until(deadline) <= 0 {
				return activityAnswer{next: cursor}
			}
		}
	}}
}

// runtimeLogActivitySources follow the runtime's own records: message
// history and the administrator lines through the messages service's
// program, the Memory lines through the resource service's program. One
// wait serves both when they are the same program, as they are in the
// composed runtime.
func runtimeLogActivitySources(ctx context.Context) []activitySource {
	targets := map[string][]string{}
	order := []string{}
	add := func(program string, sections ...string) {
		if _, ok := targets[program]; !ok {
			order = append(order, program)
		}
		targets[program] = append(targets[program], sections...)
	}
	resolve, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, target, err := messageActivityHistory(resolve); err == nil {
		add(target.Program, "messages", "elevated")
	}
	if target, err := memoryActivityTarget(resolve); err == nil {
		add(target.Program, "memory")
	}
	sources := make([]activitySource, 0, len(order))
	for _, program := range order {
		target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
		sources = append(sources, logActivitySource("log:"+program, targets[program], target, runtimeRecordSections))
	}
	return sources
}

// runtimeRecordSections names the sections one runtime record shows, by the
// same tests the section routes read it with.
func runtimeRecordSections(record logwire.Record) []string {
	event := record.Attrs["oa_event"]
	switch {
	case record.Msg == "Application message" || record.Attrs["oa_message"] != "":
		return []string{"messages"}
	case event == memoryEventLabel || event == memoryEventFreed || event == memoryEventForeign:
		return []string{"memory"}
	case event == elevatedActivityEvent || event == openLaterActivityEvent || event == rightsChangeActivityEvent ||
		event == hostRetirementActivityEvent || event == hostBindingMismatchActivityEvent || event == waitingNoticeFailureActivityEvent ||
		event == rightsIntegrityActivityEvent || event == rightsUnavailableActivityEvent || event == repinActivityEvent ||
		event == connectRulesEvent || event == connectRemovedEvent || event == commandAllowedEvent || event == registrationRefusedEvent,
		record.Msg == "abstraction.facade/appmodel@1" && record.Attrs["operation"] == "application.command":
		return []string{"elevated"}
	}
	return nil
}

// agentExitActivitySources follow the enrolled programs the page shows: the
// connectors of the integration catalogue's entries. Each program keeps its
// own history target and sealed cursor.
func agentExitActivitySources(ctx context.Context, agent string) []activitySource {
	if agent == "all" {
		var out []activitySource
		for _, e := range integrations.All() {
			out = append(out, agentExitActivitySources(ctx, e.Name)...)
		}
		return out
	}
	party := setup.AgentParty(agent)
	if _, ok := integrations.Named(agent); !ok {
		return nil
	}
	hold, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	image, err := activityAgentHold(hold, party)
	if err != nil {
		return nil
	}
	program := image.Program()
	//unchecked: the hold only named the program; its release has no reader.
	_ = image.Close()
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
	return []activitySource{logActivitySource("exits:"+agent, []string{"exits"}, target, func(record logwire.Record) []string {
		if record.Attrs["oa_event"] == "agent.start.exit" {
			return []string{"exits"}
		}
		return nil
	})}
}

// panelChanges wakes the Activity page on this Panel's own writes: its
// installer-request record (activity_app_requests.go) has no OA service,
// and the Panel's process is its one writer.
var panelChanges = newPanelSignal()

type panelSignal struct {
	mu      sync.Mutex
	epoch   string
	count   uint64
	changed chan struct{}
}

func newPanelSignal() *panelSignal {
	var b [8]byte
	//unchecked: crypto/rand.Read never fails on supported platforms.
	_, _ = rand.Read(b[:])
	return &panelSignal{epoch: hex.EncodeToString(b[:]), changed: make(chan struct{})}
}

// bump records one write and wakes every wait.
func (s *panelSignal) bump() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *panelSignal) cursor() (string, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch + "." + strconv.FormatUint(s.count, 10), s.changed
}

func appRequestsActivitySource(activity applicationActivityLog) activitySource {
	sections := []string{"app-requests"}
	return activitySource{name: "app-requests", sections: sections, observe: func(ctx context.Context, after string, wait time.Duration) activityAnswer {
		path, _ := activity.file()
		var fromDisk <-chan struct{}
		if path != "" && wait > 0 {
			// Arm before reading the stamp so a separate Presenter write
			// between the read and wait cannot be lost.
			source, err := watch.NewDirSource([]string{filepath.Dir(path)}, []string{path}, activityChangesSettle)
			if err == nil {
				defer source.Close()
				fromDisk = source.Changes()
			}
		}
		cursor := func() (string, <-chan struct{}) {
			local, changed := panelChanges.cursor()
			if path == "" {
				return local, changed
			}
			raw, err := cas.ReadLimitContext(ctx, path, applicationActivityBytes)
			if err != nil {
				return local, changed
			}
			sum := sha256.Sum256(raw)
			return local + "." + hex.EncodeToString(sum[:]), changed
		}
		current, changed := cursor()
		if after == "" || after != current {
			return activityAnswer{next: current, changed: sections}
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		for {
			select {
			case <-changed:
			case _, open := <-fromDisk:
				if !open {
					fromDisk = nil
				}
			case <-t.C:
				return activityAnswer{next: after}
			case <-ctx.Done():
				return activityAnswer{next: after}
			}
			current, changed = cursor()
			if current != after {
				return activityAnswer{next: current, changed: sections}
			}
		}
	}}
}
