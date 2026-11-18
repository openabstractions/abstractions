package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The Activity timeline's administrator lines (rights RIGHTS-R27, owner
// 2026-11-11): the runtime writes one record to its own log the first time
// in a runtime session a program running as administrator on this account is
// admitted without a question (serve runtime_elevated.go). Each is one row,
// "<App> ran as administrator; OpenAbstractions didn't ask". The runtime's
// history is read like the message audit, through the runtime program the
// installation expects (messageActivityHistory).

const (
	elevatedActivityEvent = "rights.elevated.session"
	elevatedActivityPages = 8
	repinActivityEvent    = "application.repinned"
	connectRulesEvent     = grants.ConnectActivityEvent
	connectRemovedEvent   = "application.connect.rules.removed"
	commandAllowedEvent   = "application.command.allowed"
)

// activityElevated reads retained runtime events for the timeline.
func (p *servicePanel) activityElevated(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	reader, target, err := messageActivityHistory(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	out := activityPage{Outcome: "page", Events: []activityEvent{}, Complete: true}
	names := p.programTitler(ctx)
	cursor := ""
	edits := map[[2]string]bool{}
	connect := newConnectUndoHistory()
	noticeFailures := map[string]bool{}
	rebuilds := map[[3]string]activityRebuild{}
	commands := map[[4]string]activityRebuild{}
	changes := &appChangeLister{ctx: ctx, names: names, listings: map[[2]string]map[string]appmodel.CommandSpec{}}
	for range elevatedActivityPages {
		page, err := reader.Read(target, cursor, 64, 65536)
		if err != nil {
			panelError(w, err)
			return
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			out.Outcome = page.Outcome.String()
			out.Events = []activityEvent{}
			break
		}
		for _, record := range page.Records {
			connect.observe(record)
			if event, ok := elevatedActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := setAsideActivityLine(record); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := openLaterActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := rightsChangeActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := hostRetirementActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := registrationRefusedActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := hostBindingMismatchActivityLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := rightsStateActivityLine(record); ok {
				out.Events = append(out.Events, event)
			} else if record.Attrs["oa_event"] == repinActivityEvent {
				out.Events = appendActivityRebuild(out.Events, rebuilds, record, names)
			} else if record.Attrs["oa_event"] == commandAllowedEvent {
				out.Events = appendActivityAllowedCommand(out.Events, commands, record, names)
			} else if event, ok := activityConnectLine(record, names); ok {
				out.Events = append(out.Events, event)
			} else if event, ok := waitingNoticeFailureActivityLine(record); ok {
				id := record.Attrs["event_id"]
				if id == "" || !noticeFailures[id] {
					noticeFailures[id] = true
					out.Events = append(out.Events, event)
				}
			} else if event, key, ok := changes.line(record); ok && !edits[key] {
				edits[key] = true
				out.Events = append(out.Events, event)
			}
		}
		if page.AtEnd || page.Next == "" || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	for i := range out.Events {
		event := &out.Events[i]
		if event.Undo == nil || !event.Undo.Connect {
			continue
		}
		if _, reason := connect.keys(connectUndoRef{at: event.At, line: event.Undo.Line}); reason != "" {
			event.Undo = nil
			event.Result = reason
		}
	}
	panelJSON(w, out)
}

// registrationRefusedEvent is the runtime's record of a registration
// refused for its name (serve application_v3_registration.go). Its line
// reads as an installer's refused registration does.
const registrationRefusedEvent = "application.registration.refused"

func registrationRefusedActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program, cause := record.Attrs["program"], record.Attrs["cause"]
	if record.Attrs["oa_event"] != registrationRefusedEvent || !rightsText(program, 4096) || !rightsText(cause, 512) {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	// The row names the program by its own name. The name the registration
	// claimed is the program's words, and reads only as quoted text.
	what := "Its installer asked to connect it"
	if claimed := record.Attrs["title"]; claimed != "" && rightsText(claimed, 256) {
		what += " as \u201c" + claimed + "\u201d"
	}
	return activityEvent{At: at.UnixMilli(), App: names.name(program), Program: program,
		What: what, Result: "Couldn't connect: " + cause}, true
}

type activityRebuild struct {
	index int
	count int
}

func activityConnectLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program := record.Attrs["program"]
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil || !rightsText(program, 4096) {
		return activityEvent{}, false
	}
	event := activityEvent{At: at.UnixMilli(), App: names.name(program), Program: program}
	switch record.Attrs["oa_event"] {
	case connectRulesEvent:
		event.What = "Connected the app"
		if line := record.Attrs["line"]; line != "" && record.Attrs[grants.ConnectActivityDigest] != "" {
			event.Undo = &activityUndo{At: event.At, Line: line, Connect: true}
		}
		if record.Attrs["migration"] == "true" {
			event.What = "Kept what " + event.App + " could do before the update"
		}
	case connectRemovedEvent:
		event.What = "Removed the permissions granted by Connect"
	default:
		return activityEvent{}, false
	}
	return event, true
}

func appendActivityAllowedCommand(events []activityEvent, days map[[4]string]activityRebuild, record logwire.Record, names *programTitler) []activityEvent {
	app, program, command := record.Attrs["app"], record.Attrs["program"], record.Attrs["command"]
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil || !validApplicationName(app) || !rightsText(program, 4096) || !rightsText(command, 128) {
		return events
	}
	day := [4]string{app, program, command, at.Local().Format(time.DateOnly)}
	group := days[day]
	if group.count == 0 {
		title := record.Attrs["title"]
		if !rightsText(title, 256) {
			title = app
		}
		group.index = len(events)
		events = append(events, activityEvent{App: names.name(program), Program: program,
			What: "Used " + command + " in " + title + " with your permission"})
	}
	group.count++
	days[day] = group
	event := &events[group.index]
	event.At = max(event.At, at.UnixMilli())
	if group.count > 1 {
		event.Result = fmt.Sprintf("%d calls", group.count)
	}
	return events
}

func appendActivityRebuild(events []activityEvent, days map[[3]string]activityRebuild, record logwire.Record, names *programTitler) []activityEvent {
	app, program := record.Attrs["app"], record.Attrs["program"]
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil || app == "" || len(app) > 64 || program == "" || len(program) > 4096 {
		return events
	}
	day := [3]string{app, program, at.Local().Format(time.DateOnly)}
	group, found := days[day]
	if !found {
		group.index = len(events)
		events = append(events, activityEvent{App: names.name(program), Program: program, What: "Updated the registered app"})
	}
	group.count++
	days[day] = group
	event := &events[group.index]
	event.At = max(event.At, at.UnixMilli())
	event.Result = "1 update at the same path"
	if group.count > 1 {
		event.Result = fmt.Sprintf("%d updates at the same path", group.count)
	}
	return events
}

// elevatedActivityLine is one administrator line, or false for any other
// record. A record without a readable time or program is left out.
func elevatedActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program := record.Attrs["program"]
	if record.Attrs["oa_event"] != elevatedActivityEvent || program == "" || len(program) > 4096 {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	return activityEvent{At: at.UnixMilli(), App: names.name(program), Program: program, What: "Ran as administrator", Result: "OpenAbstractions didn't ask"}, true
}

// The runtime's records of a stored record it could not read and set aside,
// and of one it took back once it could (serve records_set_aside.go).
const (
	setAsideActivityEvent = "records.set_aside"
	restoredActivityEvent = "records.restored"
)

// setAsideActivityLine is one set-aside or restored record, attributed to
// OpenAbstractions: "Set aside <record>" with the store and the reason.
func setAsideActivityLine(record logwire.Record) (activityEvent, bool) {
	event, name, store := record.Attrs["oa_event"], record.Attrs["record"], record.Attrs["store"]
	if event != setAsideActivityEvent && event != restoredActivityEvent || name == "" || len(name) > 4096 {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	if store == "" {
		store = "its records"
	}
	if event == restoredActivityEvent {
		return activityEvent{At: at.UnixMilli(), App: "OpenAbstractions", What: "Took back " + name + " in " + store, Result: "Readable again"}, true
	}
	return activityEvent{At: at.UnixMilli(), App: "OpenAbstractions", What: "Set aside " + name + " in " + store, Result: "Couldn't read it; everything else keeps working"}, true
}

// openLaterActivityEvent is the runtime's record of an agent's open that the
// person allowed after the agent's call ended (serve
// application_v3_open_later.go, architect ruling 2026-11-22).
const openLaterActivityEvent = "applications.open.later"

// openLaterActivityLine is one deferred open, attributed to the agent that
// asked: "Open <App> after your Allow" and what came of it.
func openLaterActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program, title := record.Attrs["program"], record.Attrs["title"]
	if record.Attrs["oa_event"] != openLaterActivityEvent || program == "" || len(program) > 4096 {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	if title == "" {
		title = record.Attrs["application"]
	}
	result := "Not opened: something changed since the question"
	switch {
	case record.Attrs["outcome"] == "ready":
		result = "Opened"
	case record.Attrs["reason"] == "blocked":
		result = "Not opened: you blocked it"
	case record.Attrs["outcome"] != "unavailable" && record.Attrs["outcome"] != "forbidden":
		result = "Not opened: " + title + " did not start"
	}
	return activityEvent{At: at.UnixMilli(), App: names.name(program), Program: program, What: "Open " + title + " after your Allow", Result: result}, true
}

// appChangeLister turns the runtime's attributed appmodel@1 command audit
// into Activity lines (ruling 2026-11-28 1.5). It reads each app instance's
// live command listing once per page build.
type appChangeLister struct {
	ctx      context.Context
	names    *programTitler
	listings map[[2]string]map[string]appmodel.CommandSpec
}

// line is one applied edit, commit or destroy call that changed the app's
// revision, made by a program other than the app itself. Its key is the
// instance and the committed revision: a replay cannot advance the revision
// and writes no second line.
func (c *appChangeLister) line(record logwire.Record) (activityEvent, [2]string, bool) {
	if record.Msg != "abstraction.facade/appmodel@1" || record.Attrs["operation"] != "application.command" {
		return activityEvent{}, [2]string{}, false
	}
	call, err := appmodel.DecodeCallRecord([]byte(record.Attrs["call_record"]))
	if err != nil || call.Application == "" || call.Command == "" || call.Class == nil ||
		(*call.Class != appmodel.CommandClassEdit && *call.Class != appmodel.CommandClassCommit && *call.Class != appmodel.CommandClassDestroy) ||
		call.Outcome != appmodel.CommandOutcomeApplied.String() || call.Reason != "" || call.Instance == "" ||
		call.RevisionBefore == "" || call.RevisionAfter == "" || call.RevisionBefore == call.RevisionAfter {
		return activityEvent{}, [2]string{}, false
	}
	caller := record.Attrs["regarding"]
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil || caller == "" {
		return activityEvent{}, [2]string{}, false
	}
	title := call.Application
	if c.names != nil {
		for _, entry := range c.names.registered {
			if entry.Descriptor.Name != call.Application {
				continue
			}
			if product.SameProgram(entry.Descriptor.Program, caller) {
				return activityEvent{}, [2]string{}, false
			}
			title = appEntryTitle(entry)
			break
		}
	}
	command, result := call.Command, "Applied"
	if spec, ok := c.command(call.Application, call.Instance, call.Command); ok {
		if spec.Title != "" {
			command = spec.Title
		}
		if spec.Undoable {
			result = "Undo it in " + title
		}
	}
	return activityEvent{At: at.UnixMilli(), App: c.names.name(caller), Program: caller,
		What: "Changed " + title + ": " + command, Result: result}, [2]string{call.Instance, call.RevisionAfter}, true
}

// command is name in the instance's live listing. An unreadable listing
// writes one log line, and the line keeps the command name.
func (c *appChangeLister) command(app, instance, name string) (appmodel.CommandSpec, bool) {
	key := [2]string{app, instance}
	listing, read := c.listings[key]
	if !read {
		listing = map[string]appmodel.CommandSpec{}
		c.listings[key] = listing
		transport, err := appStopTransport(c.ctx)
		if err == nil {
			var listed applications.CommandsResult
			listed, err = applications.NewApplicationsClient(transport).Commands(appmodel.CommandsQuery{Application: app, Instance: instance})
			if err == nil && (listed.Outcome != applications.OutcomePage || listed.Answer == nil || listed.Answer.Outcome != appmodel.ReadingOutcomePage) {
				err = errors.New("the app connection answered " + listed.Outcome.String() + " " + listed.Reason)
			}
			if err == nil {
				for _, spec := range listed.Answer.Commands {
					listing[spec.Name] = spec
				}
			}
		}
		if err != nil {
			slog.Warn("the commands of {app} are unreadable; its changes show command names: {cause}", "component", "activity", "app", app, "cause", err)
		}
	}
	spec, ok := listing[name]
	return spec, ok
}
