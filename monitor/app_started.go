package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/appmodelcall"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// An app integration records a server OpenAbstractions started for it
// (architect ruling 2026-11-12). OA keeps one file per application,
//
//	<local app data>\OpenAbstractions\started\<application>.json
//	{"v":1, "application", "title", "started_unix_ms", "port",
//	 "processes":[{"pid":N, "created":"<FILETIME>"}, ...]}
//
// The file names only the processes the integration started, the launcher
// first. While a recorded process runs with its recorded creation time, the
// app's page shows "<title> is running (started by OpenAbstractions for
// <app>)". The app that asked comes from the runtime's own log: one
// applications.owned.start line per owned host the runtime started, naming
// the opening program and the host's PID and creation time
// (serve/application_owned_start_record.go). The launcher's parent is that
// host: the line whose host PID is the launcher's parent and whose host was
// created before the launcher names the app.
//
// The line carries Stop when the app's kept manifest restricts a command
// whose verb is stop to the instance's starter (rulings 2026-11-26, starter
// command and person call marker). Stop calls that <kind>.stop on each
// instance OA started for the app, through the gateway's applications@3 Call
// as the bound Panel, which the gateway admits without a start receipt and
// marks by_person. The application ends its server once its current work is
// done. After appStopGrace the Panel stops each recorded process that still
// runs, by PID and creation time, then removes the record. The person's Stop
// ends the server even when the application does not answer.

// appStopGrace bounds the wait for the current prompt; tests shorten it.
var appStopGrace = 5 * time.Minute

type appStartedProcess = supervision.StartProcess
type appStartedRecord = supervision.StartRecord

// appStarted is the facts' part: the page's line, and whether it offers
// Stop (the kept manifest declares a starter-only stop).
type appStarted struct {
	Line       string `json:"line"`
	Occurrence string `json:"occurrence"`
	Stop       bool   `json:"stop"`
}

// appStartedFolder is OA's started folder; tests replace it.
var appStartedFolder = func() (string, error) {
	local, _, err := accountFolders()
	if err != nil {
		return "", err
	}
	return filepath.Join(local, "OpenAbstractions", "started"), nil
}

// readAppStarted is name's record while one of its processes runs.
func readAppStarted(name string) (appStartedRecord, string, bool) {
	folder, err := appStartedFolder()
	if err != nil {
		return appStartedRecord{}, "", false
	}
	r, ok := supervision.ReadStartRecord(filepath.Join(folder, name+".json"), name)
	if !ok {
		return appStartedRecord{}, folder, false
	}
	for _, p := range r.Processes {
		if appProcessRuns(p) {
			return r, folder, true
		}
	}
	// OA repairs its own records: one whose processes all ended goes.
	pruneAppStart(context.Background(), folder, name, r)
	return appStartedRecord{}, folder, false
}

// appStartedLine is the page's sentence about a running server; opener is
// the title of the app that asked, "" for the person's own Open or when the
// runtime's record is unreadable.
func appStartedLine(title string, r appStartedRecord, opener string) string {
	if r.Title != "" {
		title = r.Title
	}
	by := "OpenAbstractions"
	if opener != "" {
		by += " for " + opener
	}
	return title + " is running (started by " + by + ")"
}

// ownedStartEvent is the runtime's log line of an owned host start.
const ownedStartEvent = "applications.owned.start"

// appStartedPages bounds the runtime log pages one join reads.
const appStartedPages = 8

// appStartedOpeners keeps each launcher's join, so the page's reread every
// ten seconds reads the runtime's log once per server.
var appStartedOpeners sync.Map

// appStartedOpener is the program whose open started the host that started
// record's launcher, "" when the runtime's log names none. A log that cannot
// be read degrades to "" with one log line.
func appStartedOpener(ctx context.Context, name string, record appStartedRecord) string {
	launcher := record.Processes[0]
	key := name + "\x00" + strconv.Itoa(launcher.PID) + "\x00" + launcher.Created
	if known, ok := appStartedOpeners.Load(key); ok {
		return known.(string)
	}
	parent, ok := appProcessParent(launcher.PID)
	born, err := strconv.ParseUint(launcher.Created, 10, 64)
	if !ok || err != nil {
		return ""
	}
	reader, target, err := messageActivityHistory(ctx)
	if err != nil {
		slog.Warn("who opened {app} is unknown: {cause}", "component", "app page", "app", name, "cause", err)
		return ""
	}
	opener, latest, cursor := "", uint64(0), ""
	for range appStartedPages {
		page, err := reader.Read(target, cursor, 64, 65536)
		if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
			slog.Warn("who opened {app} is unknown: the runtime's log is unreadable", "component", "app page", "app", name)
			return opener
		}
		for _, line := range page.Records {
			a := line.Attrs
			created, err := strconv.ParseUint(a["host_created"], 10, 64)
			if a["oa_event"] != ownedStartEvent || a["application"] != name || a["host_pid"] != strconv.Itoa(parent) || err != nil || created > born || created < latest {
				continue
			}
			opener, latest = a["opener"], created
		}
		if page.AtEnd || page.Next == "" || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	if latest != 0 {
		appStartedOpeners.Store(key, opener)
	}
	return opener
}

// appStopTransport is the Panel's applications@3 route, the binding the app
// page's native owner uses; a test replaces it.
var appStopTransport = func(ctx context.Context) (applications.ApplicationsTransport, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return panelApplicationsTransport(binding.Transport()).WithContext(ctx), nil
}

// appStopTarget is what the Panel's Stop calls: the starter-only stop the
// kept manifest declares and the instances OA started for the app.
type appStopTarget struct {
	command   string
	instances []string
}

// appStopRead reads name's kept manifest and owned instances through
// applications@3 Observe as the Panel. command is "" when the manifest
// declares no starter-only stop.
func appStopRead(gateway *applications.ApplicationsClient, name string) (appStopTarget, error) {
	page, err := gateway.Observe(applications.Query{Application: name, Limit: 1})
	if err != nil {
		return appStopTarget{}, err
	}
	if page.Outcome != applications.OutcomePage {
		return appStopTarget{}, errors.New("the registry answered " + page.Outcome.String() + " " + page.Reason)
	}
	for i := range page.Registrations {
		manifest, reading, ok := nativeApplicationFacet(&page.Registrations[i], name)
		if !ok {
			continue
		}
		target := appStopTarget{command: appStarterStop(manifest)}
		if reading != nil {
			target.instances = reading.OwnedInstances
		}
		return target, nil
	}
	return appStopTarget{}, nil
}

// appStarterStop is the command m restricts to the instance's starter whose
// verb is stop (<kind>.stop), offered in the class its request names, or "".
func appStarterStop(m *registrationwire.Manifest) string {
	for _, r := range m.Requests {
		command, ok := grants.DecodeStarterCommandResource([]byte(r.Resource))
		kind, found := strings.CutSuffix(command, ".stop")
		if !ok || !found || kind == "" {
			continue
		}
		for _, offered := range m.Offers.Commands {
			if offered.Name == command && r.Action == "abstraction.facade/command."+offered.Class.String() {
				return command
			}
		}
	}
	return ""
}

// appStopOffered reports whether name's page offers Stop. A manifest the
// Panel cannot read hides it, with one log line.
func appStopOffered(ctx context.Context, name string) bool {
	transport, err := appStopTransport(ctx)
	if err == nil {
		var target appStopTarget
		if target, err = appStopRead(applications.NewApplicationsClient(transport), name); err == nil {
			return target.command != ""
		}
	}
	slog.Warn("whether {app} offers Stop is unknown: {cause}", "component", "app page", "app", name, "cause", err)
	return false
}

// appStopArguments fills each member a command's input_schema requires with
// the first value it allows (const, else the first enum value) and leaves
// every optional member out. ok is false when a required member allows any
// value, which the Panel has no answer for, or when the result fails the
// gateway's own check.
func appStopArguments(schema string) (string, bool) {
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Const *json.RawMessage  `json:"const"`
			Enum  []json.RawMessage `json:"enum"`
		} `json:"properties"`
	}
	if json.Unmarshal([]byte(schema), &s) != nil {
		return "", false
	}
	arguments := map[string]json.RawMessage{}
	for _, member := range s.Required {
		property := s.Properties[member]
		switch {
		case property.Const != nil:
			arguments[member] = *property.Const
		case len(property.Enum) > 0:
			arguments[member] = property.Enum[0]
		default:
			return "", false
		}
	}
	raw, err := json.Marshal(arguments)
	if err != nil || appmodelcall.Check(schema, &appmodel.GatewayCall{Arguments: appmodel.Raw(raw)}) != "" {
		return "", false
	}
	return string(raw), true
}

// appStopAnswer is what one instance's stop call came to.
type appStopAnswer uint8

const (
	appStopUnanswered appStopAnswer = iota // no answer: the backstop decides
	appStopApplied
	appStopRefused
)

// appStopCall calls command on instance as the Panel with a fresh outer
// key. reason is a refusal's plain words.
func appStopCall(gateway *applications.ApplicationsClient, name, instance, command string) (appStopAnswer, string) {
	listed, err := gateway.Commands(appmodel.CommandsQuery{Application: name, Instance: instance})
	if err != nil || listed.Outcome != applications.OutcomePage || listed.Answer == nil || listed.Answer.Outcome != appmodel.ReadingOutcomePage {
		slog.Warn("{app}'s commands on {instance} are unreadable: {outcome} {reason} {cause}", "component", "app page", "app", name, "instance", instance, "outcome", listed.Outcome, "reason", listed.Reason, "cause", err)
		return appStopUnanswered, ""
	}
	i := slices.IndexFunc(listed.Answer.Commands, func(c appmodel.CommandSpec) bool { return c.Name == command })
	if i < 0 {
		slog.Info("{app}'s instance {instance} serves no {command}", "component", "app page", "app", name, "instance", instance, "command", command)
		return appStopUnanswered, ""
	}
	arguments, ok := appStopArguments(listed.Answer.Commands[i].InputSchema)
	if !ok {
		return appStopRefused, "its stop asks for a value the Panel cannot choose"
	}
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return appStopUnanswered, ""
	}
	result, err := gateway.Call(key, appmodel.GatewayCall{Application: name, Instance: instance, Tool: command, Arguments: appmodel.Raw(arguments)})
	if err != nil {
		slog.Warn("{app}'s {command} on {instance} did not answer: {cause}", "component", "app page", "app", name, "command", command, "instance", instance, "cause", err)
		return appStopUnanswered, ""
	}
	switch result.Outcome {
	case applications.OutcomeApplied:
	case applications.OutcomeUnknown, applications.OutcomeUnavailable:
		slog.Warn("{app}'s {command} on {instance} did not answer: {outcome} {reason}", "component", "app page", "app", name, "command", command, "instance", instance, "outcome", result.Outcome, "reason", result.Reason)
		return appStopUnanswered, ""
	default:
		return appStopRefused, appStopReason(result.Outcome.String(), result.Reason)
	}
	if result.Answer == nil || result.Answer.Result == nil {
		return appStopUnanswered, ""
	}
	switch answer := result.Answer.Result; answer.Outcome {
	case appmodel.CommandOutcomeApplied, appmodel.CommandOutcomeAccepted:
		return appStopApplied, ""
	case appmodel.CommandOutcomeUnknown, appmodel.CommandOutcomeUnavailable, appmodel.CommandOutcomeFailed:
		slog.Info("{app}'s {command} on {instance} answered {outcome} {reason}", "component", "app page", "app", name, "command", command, "instance", instance, "outcome", answer.Outcome, "reason", answer.Reason)
		return appStopUnanswered, ""
	default:
		return appStopRefused, appStopReason(answer.Outcome.String(), answer.Reason)
	}
}

// appStopReason is a refusal in plain words: the application's own
// sentence, else the outcome in words.
func appStopReason(outcome, reason string) string {
	switch {
	case strings.Contains(reason, " "):
		return strings.TrimSuffix(reason, ".")
	case outcome == "not_permitted" || outcome == "forbidden":
		return "OpenAbstractions did not allow the Panel to stop it"
	}
	return "it answered " + strings.ReplaceAll(outcome, "_", " ")
}

// appStop is the Stop of a server OpenAbstractions started for name.
func (p *servicePanel) appStop(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	record, folder, ok := readAppStarted(name)
	if !ok {
		panelJSON(w, appActionReply{Outcome: "applied", Message: "It has already stopped."})
		return
	}
	title := shownAppTitle(name, record.Title, "")
	if title == "" {
		title = name
	}
	if body.StartOccurrence != record.Occurrence() {
		panelJSON(w, appActionReply{Outcome: "stale", Message: "The running instance changed. Review it before stopping it."})
		return
	}
	transport, err := appStopTransport(r.Context())
	if err != nil {
		panelError(w, errors.New(title+" could not be asked to stop: "+err.Error()))
		return
	}
	gateway := applications.NewApplicationsClient(transport)
	target, err := appStopRead(gateway, name)
	if err != nil {
		panelError(w, errors.New(title+" could not be asked to stop: "+err.Error()))
		return
	}
	if target.command == "" {
		panelJSON(w, appActionReply{Outcome: "refused", Message: title + " cannot be stopped from the Panel."})
		return
	}
	// One applied stop is the answer. With none, the first refusal is,
	// and an instance that did not answer leaves the backstop to decide.
	answer, refusal := appStopUnanswered, ""
	for _, instance := range target.instances {
		got, reason := appStopCall(gateway, name, instance, target.command)
		switch {
		case got == appStopApplied:
			answer = appStopApplied
		case got == appStopRefused && answer == appStopUnanswered && refusal == "":
			answer, refusal = appStopRefused, reason
		}
	}
	// The person's Stop ends the instance whatever the application answered:
	// the backstop runs after every Stop of the current occurrence.
	p.logAction(r.Context(), "application.stop", map[string]string{"application.name": name})
	go appFinishStop(context.Background(), folder, name, record)
	if answer == appStopRefused {
		panelJSON(w, appActionReply{Outcome: "applied", Message: title + " did not stop: " + refusal + ". OpenAbstractions stops it within " + appStopWait() + "."})
		return
	}
	if answer == appStopApplied {
		panelJSON(w, appActionReply{Outcome: "applied", Message: title + " stops once its current prompt ends."})
		return
	}
	panelJSON(w, appActionReply{Outcome: "applied", Message: title + " did not answer. OpenAbstractions stops it within " + appStopWait() + "."})
}

// appStopWait is appStopGrace in the page's words.
func appStopWait() string {
	if minutes := int(appStopGrace / time.Minute); minutes > 1 {
		return strconv.Itoa(minutes) + " minutes"
	}
	return "a minute"
}

// appFinishStop waits up to appStopGrace for the recorded processes to end,
// stops those still running by PID, and removes the record.
func appFinishStop(ctx context.Context, folder, name string, record appStartedRecord) {
	deadline := time.Now().Add(appStopGrace)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		running := false
		for _, process := range record.Processes {
			running = running || appProcessRuns(process)
		}
		if !running {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	err := supervision.ForceStopStartRecord(ctx, filepath.Join(folder, name+".json"), record, func(processes []appStartedProcess) {
		for _, process := range processes {
			if appProcessRuns(process) {
				if err := appStopProcess(process); err != nil {
					slog.Warn("{app}'s process {p_i_d} did not stop: {cause}", "component", "app page", "app", name, "p_i_d", process.PID, "cause", err)
				}
			}
		}
	})
	if err != nil && !errors.Is(err, supervision.ErrStartChanged) {
		slog.Warn("{app}'s stop could not be confirmed: {cause}", "component", "app page", "app", name, "cause", err)
	}
	pruneAppStart(ctx, folder, name, record)
}

func pruneAppStart(ctx context.Context, folder, name string, record appStartedRecord) {
	_ = supervision.PruneStartRecord(ctx, filepath.Join(folder, name+".json"), record, appProcessRuns)
}
