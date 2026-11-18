package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// An open whose application is still starting (architect ruling 2026-11-12,
// adopters/comfyui/connector/README.md, "OA starts a Comfy Desktop install" point 5). The application answers its
// open verb not ready with the reason "starting:<phase>: <sentence>" and
// keeps a context named startup whose entity carries phase and cause
// (adopters/comfyui/node/oa_native_host.py). The gateway then follows the
// start up to the call's wait_ms: it reads that context once and then waits on
// its changes (architect ruling 2026-11-26, app_changes read permit). It answers:
//
//   - opened, with the instance, once phase reads running;
//   - unavailable with the application's plain cause once it reads failed;
//   - starting with the phase and a handle once wait_ms ran out. A later
//     call with that handle, alone or with wait_ms, follows the same start.
//
// The follow uses oa_applications_describe, then app_read and app_changes
// with require_read_permit. It asks the person nothing and starts nothing.

const (
	openWaitDefault = 20 * time.Second
	openWaitMax     = 10 * time.Minute
	// openChangesWaitMax is the longest wait_ms app_changes takes.
	openChangesWaitMax = 30 * time.Second
	openHandleLife     = time.Hour
	openHandleLimit    = 64
	startupContext     = "startup"
	// openPersonFloor is the least time an open waits for the person to
	// answer OA's "Open <app>?" question. A person needs minutes to notice a
	// popup (installed check 2026-11-21). A runtime that keeps the question
	// up after the call (architect ruling 2026-11-22) answers sooner, with
	// the question id and the open handle.
	openPersonFloor = 5 * time.Minute
)

// openPersonWait is how long an open waits for the person's answer: the
// caller's wait_ms, at least openPersonFloor and at most openWaitMax.
func openPersonWait(wait time.Duration) time.Duration {
	return min(max(wait, openPersonFloor), openWaitMax)
}

// openPhaseWords are the person-facing words of each starting phase.
var openPhaseWords = map[string]string{
	"launching":            "launching",
	"verifying":            "launching",
	"idle":                 "launching",
	"loading_custom_nodes": "loading custom nodes",
	"listening":            "listening",
	"already_running":      "already starting in the person's own app",
}

type openHandle struct {
	application string
	instance    string
	title       string
	phase       string
	question    string
	expires     time.Time
}

// openHandles are this gateway process's handles of deferred and starting opens.
type openHandles struct {
	mu      sync.Mutex
	handles map[string]openHandle
}

func (h *openHandles) add(application, instance, title, phase string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	handle := base64.RawURLEncoding.EncodeToString(raw)
	h.remember(handle, openHandle{application: application, instance: instance, title: title, phase: phase})
	return handle, nil
}

func (h *openHandles) remember(handle string, value openHandle) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if h.handles == nil {
		h.handles = map[string]openHandle{}
	}
	for key, value := range h.handles {
		if now.After(value.expires) {
			delete(h.handles, key)
		}
	}
	if _, exists := h.handles[handle]; !exists && len(h.handles) >= openHandleLimit {
		var oldest string
		for key, value := range h.handles {
			if oldest == "" || value.expires.Before(h.handles[oldest].expires) {
				oldest = key
			}
		}
		delete(h.handles, oldest)
	}
	value.expires = now.Add(openHandleLife)
	h.handles[handle] = value
}

func (h *openHandles) get(handle string) (openHandle, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	value, ok := h.handles[handle]
	if !ok || time.Now().After(value.expires) {
		return openHandle{}, false
	}
	return value, true
}

func (h *openHandles) note(handle, phase string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if value, ok := h.handles[handle]; ok {
		value.phase = phase
		h.handles[handle] = value
	}
}

type openInputError struct {
	reason  string
	message string
}

func (e openInputError) Error() string { return e.message }

const openVerbsHint = " Open verbs are listed in oa_applications_describe under open_verbs."

var errOpenHandle = openInputError{"invalid_handle", "The open handle is unavailable in this chat connection. Follow the returned handle in the chat connection that received it. If you still need to open the application from here, use its declared verb and payload."}

// openArguments takes handle and wait_ms out of an open's arguments. With a
// handle, the other arguments are not needed and are passed over.
// openGivenWait is the agent's own wait_ms, when it passed one: the cap on
// the runtime's wait for the person's answer.
func openGivenWait(raw json.RawMessage) (int64, bool) {
	var fields struct {
		WaitMs *int64 `json:"wait_ms"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.WaitMs == nil || *fields.WaitMs < 0 {
		return 0, false
	}
	return min(*fields.WaitMs, openWaitMax.Milliseconds()), true
}

func openArguments(raw json.RawMessage) (json.RawMessage, string, time.Duration, error) {
	fields := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, "", 0, openInputError{"invalid_arguments", "Pass oa_applications_open arguments as a JSON object."}
		}
	}
	wait := openWaitDefault
	if value, ok := fields["wait_ms"]; ok {
		var ms int64
		if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, &ms) != nil || ms < 0 {
			return nil, "", 0, openInputError{"invalid_wait_ms", "Pass wait_ms as a non-negative whole number of milliseconds, or omit it to wait 20000 milliseconds."}
		}
		wait = time.Duration(min(ms, openWaitMax.Milliseconds())) * time.Millisecond
		delete(fields, "wait_ms")
	}
	var handle string
	if value, ok := fields["handle"]; ok {
		if json.Unmarshal(value, &handle) != nil || strings.TrimSpace(handle) == "" {
			return nil, "", 0, openInputError{"invalid_handle", "Pass handle as the non-empty string returned by oa_applications_open in this chat connection."}
		}
		return nil, handle, wait, nil
	}
	var application string
	value, ok := fields["application"]
	if !ok {
		return nil, "", 0, openInputError{"missing_application", "Pass application as the kept application's name."}
	}
	if json.Unmarshal(value, &application) != nil || strings.TrimSpace(application) == "" {
		return nil, "", 0, openInputError{"invalid_application", "Pass application as a non-empty string."}
	}
	if payload, ok := fields["payload"]; !ok {
		fields["payload"] = json.RawMessage("{}")
	} else if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, "", 0, openInputError{"invalid_payload", "Pass payload as a JSON object with the fields required by the declared verb."}
	}
	if value, ok := fields["context"]; ok && !bytes.HasPrefix(bytes.TrimSpace(value), []byte(`"`)) {
		return nil, "", 0, openInputError{"invalid_context", "Pass context as a string, or omit it."}
	}
	var verb string
	if _, ok := fields["default_verb"]; ok {
		return nil, "", 0, openInputError{"invalid_arguments", "Omit verb to use the application's only eligible open verb."}
	}
	if value, ok := fields["verb"]; ok {
		if json.Unmarshal(value, &verb) != nil || strings.TrimSpace(verb) == "" {
			return nil, "", 0, openInputError{"invalid_verb", "Pass verb as a non-empty string."}
		}
	} else {
		fields["default_verb"] = json.RawMessage("true")
	}
	rest, err := json.Marshal(fields)
	return rest, "", wait, err
}

// openStartingPhase is the phase word of an open its application answered
// starting, ok false for any other answer.
func openStartingPhase(out applications.ActivationResult) (string, bool) {
	if out.Outcome != applications.ActivationOutcomeNotReady {
		return "", false
	}
	rest, ok := strings.CutPrefix(out.Reason, "activation:refused: starting:")
	if !ok {
		return "", false
	}
	phase, _, _ := strings.Cut(rest, ":")
	return strings.TrimSpace(phase), true
}

// / startupRead is the startup entity's phase and cause.
type startupRead struct {
	phase string
	cause string
}

// startupView is the startup context's projection at revision, as the
// follow last read it (FAC-M5: {"entities": {<id>: <entity>}}).
type startupView struct {
	ref      appmodel.ContextRef
	revision string
	doc      map[string]any
}

// read is the phase and cause the view's entities carry.
func (v *startupView) read() startupRead {
	entities, _ := v.doc["entities"].(map[string]any)
	ids := make([]string, 0, len(entities))
	for id := range entities {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		entity, _ := entities[id].(map[string]any)
		properties, _ := entity["properties"].(map[string]any)
		phase, _ := properties["phase"].(string)
		cause, _ := properties["cause"].(string)
		if phase != "" {
			return startupRead{phase: phase, cause: cause}
		}
	}
	return startupRead{}
}

// errStartupRefused is a startup read or wait the runtime answered
// not_permitted. The follow ends and never retries through an
// unconditioned read.
var errStartupRefused = errors.New("the startup read is not permitted")

// readStartup reads the startup context of the instance that accepted the
// original activation once, with require_read_permit. A nil view means the
// instance lists no startup context or its read answered no page.
func readStartup(ctx context.Context, backend AppModelBackend, bounded func(context.Context, func(context.Context) error) error, application, originalInstance string) (*startupView, error) {
	var listing applications.DescribeResult
	if err := bounded(ctx, func(ctx context.Context) (err error) {
		listing, err = backend.ApplicationsDescribe(ctx, appmodel.ApplicationsQuery{})
		return err
	}); err != nil {
		return nil, err
	}
	if listing.Outcome != applications.OutcomePage || listing.Answer == nil {
		return nil, nil
	}
	for _, app := range listing.Answer.Applications {
		if app.Application != application {
			continue
		}
		for _, instance := range app.Instances {
			if instance.Instance != originalInstance {
				continue
			}
			for _, entry := range instance.Contexts {
				if entry.Context.Context != startupContext || entry.Context.Instance != originalInstance {
					continue
				}
				var out applications.CallResult
				arguments := appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: entry.Context, Entities: []string{}, Limit: 16})
				if err := bounded(ctx, func(ctx context.Context) (err error) {
					out, err = backend.ApplicationsCall(ctx, appmodel.GatewayCall{Application: application, Instance: instance.Instance, Tool: "app_read", Arguments: string(arguments), RequireReadPermit: boolp(true)})
					return err
				}); err != nil {
					return nil, err
				}
				if out.Outcome == applications.OutcomeApplied && out.Answer != nil && out.Answer.Snapshot != nil &&
					out.Answer.Snapshot.Outcome == appmodel.ReadingOutcomeNotPermitted {
					return nil, errStartupRefused
				}
				if out.Outcome != applications.OutcomeApplied || out.Answer == nil || out.Answer.Snapshot == nil ||
					out.Answer.Snapshot.Outcome != appmodel.ReadingOutcomePage || out.Answer.Snapshot.Context != entry.Context {
					return nil, nil
				}
				snapshot := out.Answer.Snapshot
				entities := map[string]any{}
				for _, entity := range snapshot.Entities {
					var properties any
					if json.Unmarshal([]byte(entity.Properties), &properties) != nil {
						continue
					}
					value := map[string]any{"id": entity.ID, "kind": entity.Kind, "label": entity.Label, "properties": properties}
					if entity.Parent != "" {
						value["parent"] = entity.Parent
					}
					entities[entity.ID] = value
				}
				return &startupView{ref: entry.Context, revision: snapshot.Revision, doc: map[string]any{"entities": entities}}, nil
			}
		}
	}
	return nil, nil
}

// startupChanges waits up to wait for the startup context's next changes,
// with require_read_permit, and applies them to view. fresh is true when the
// follow takes one fresh read instead: on gap, unavailable, any other answer
// and a patch that does not apply.
func startupChanges(ctx context.Context, backend AppModelBackend, bounded func(context.Context, func(context.Context) error) error, application string, view *startupView, wait time.Duration) (fresh bool, err error) {
	arguments := appmodel.EncodeChangesRequest(&appmodel.ChangesRequest{Context: view.ref, AfterRevision: view.revision,
		WaitMs: max(min(wait, openChangesWaitMax), 0).Milliseconds()})
	var out applications.CallResult
	if err := bounded(ctx, func(ctx context.Context) (err error) {
		out, err = backend.ApplicationsCall(ctx, appmodel.GatewayCall{Application: application, Instance: view.ref.Instance, Tool: "app_changes", Arguments: string(arguments), RequireReadPermit: boolp(true)})
		return err
	}); err != nil {
		return true, err
	}
	if out.Outcome != applications.OutcomeApplied || out.Answer == nil || out.Answer.Changes == nil {
		return true, nil
	}
	batch := out.Answer.Changes
	if batch.Outcome == appmodel.ReadingOutcomeNotPermitted {
		return false, errStartupRefused
	}
	if batch.Outcome != appmodel.ReadingOutcomePage || batch.Context != view.ref {
		return true, nil
	}
	for _, change := range batch.Changes {
		doc, err := applyJSONPatch(view.doc, []byte(change.Patch))
		next, ok := doc.(map[string]any)
		if err != nil || !ok {
			return true, nil
		}
		view.doc, view.revision = next, change.Revision
	}
	if batch.Revision != "" {
		view.revision = batch.Revision
	}
	return false, nil
}

// followDeferredOpen reads the caller's parked occurrence before following its
// bound instance. The handle never supplies permission to read the application.
func followDeferredOpen(ctx context.Context, backend AppModelBackend, bounded func(context.Context, func(context.Context) error) error, handles *openHandles,
	handle string, value openHandle, deadline time.Time) (*mcp.CallToolResult, error) {
	var listing applications.DescribeResult
	query := appmodel.OpenHandleQuery{Application: value.application, OpenHandle: handle}
	if err := bounded(ctx, func(ctx context.Context) (err error) {
		listing, err = backend.ApplicationsDescribeOpen(ctx, query)
		return err
	}); err != nil {
		return nil, err
	}
	if listing.Outcome != applications.OutcomePage || listing.Answer == nil ||
		listing.Answer.Outcome != appmodel.ReadingOutcomePage || listing.Answer.Open == nil {
		return appModelInvalid(ToolApplicationsOpen, errOpenHandle)
	}
	state := listing.Answer.Open
	if state.Handle != handle || state.Application != value.application {
		return appModelInvalid(ToolApplicationsOpen, errOpenHandle)
	}
	out := applications.ActivationResult{Outcome: applications.ActivationOutcomeUnavailable, Title: value.title, Reason: state.Reason}
	switch state.State {
	case appmodel.OpenHandleStatePending:
		out.Outcome, out.Reason = applications.ActivationOutcomeNotReady, "consent"
		return openResultAnswer(value.application, applications.OpenResult{Result: out, Question: value.question, Handle: handle}, "", "")
	case appmodel.OpenHandleStateOpened:
		if state.Instance != "" {
			out.Outcome, out.Instance = applications.ActivationOutcomeReady, state.Instance
		}
	case appmodel.OpenHandleStateRefused:
		if state.Reason == "consent" {
			out.Outcome = applications.ActivationOutcomeForbidden
			break
		}
		word, reason, _ := strings.Cut(state.Reason, ":")
		if outcome, ok := applications.ParseActivationOutcome(word); ok && outcome != applications.ActivationOutcomeReady {
			out.Outcome, out.Reason = outcome, reason
		}
		if phase, starting := openStartingPhase(out); starting && state.Instance != "" {
			value.instance, value.phase = state.Instance, phase
			return openFollow(ctx, backend, bounded, handles, handle, value, deadline)
		}
	}
	return openAnswer(value.application, out, "", "")
}

// openFollow follows a starting open until it is opened, fails or deadline
// passes: one app_read of the startup context, then app_changes waits for
// the open's remaining time. phase is the last phase known.
func openFollow(ctx context.Context, backend AppModelBackend, bounded func(context.Context, func(context.Context) error) error, handles *openHandles,
	handle string, value openHandle, deadline time.Time) (*mcp.CallToolResult, error) {
	application := value.application
	phase := value.phase
	starting := func() (*mcp.CallToolResult, error) {
		return openAnswer(application, applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "activation:refused: starting:" + phase, Title: value.title}, handle, phase)
	}
	var view *startupView
	// reads counts the reads since the last answered wait. A third read in
	// a row ends this call; its handle follows the same start.
	reads := 0
	for {
		var err error
		if view == nil {
			if reads == 2 {
				return starting()
			}
			reads++
			view, err = readStartup(ctx, backend, bounded, application, value.instance)
			if err == nil && view == nil {
				// The instance lists no startup context to follow.
				return starting()
			}
		} else {
			var fresh bool
			fresh, err = startupChanges(ctx, backend, bounded, application, view, time.Until(deadline))
			if fresh {
				view = nil
			} else if err == nil {
				reads = 0
			}
		}
		if err != nil && ctx.Err() != nil {
			return nil, err
		}
		if errors.Is(err, errStartupRefused) {
			return starting()
		}
		if view != nil {
			read := view.read()
			switch {
			case read.phase == "running" || read.phase == "browser_failed":
				return openAnswer(application, applications.ActivationResult{Outcome: applications.ActivationOutcomeReady, Instance: value.instance, Started: true, Title: value.title}, "", "")
			case read.phase == "failed" || read.phase == "exited" || read.phase == "exit_unknown":
				cause := read.cause
				if cause == "" {
					cause = map[string]string{"failed": "it did not start", "exited": "it stopped while it started", "exit_unknown": "its start could not be confirmed"}[read.phase]
				}
				return openAnswer(application, applications.ActivationResult{Outcome: applications.ActivationOutcomeUnavailable, Reason: "activation:unavailable: " + cause, Title: value.title}, "", "")
			case read.phase == "desktop_idle":
				cause := read.cause
				if cause == "" {
					cause = "it waits for the person to start it"
				}
				return openAnswer(application, applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "activation:refused: " + cause, Title: value.title}, "", "")
			case read.phase != "" && read.phase != phase:
				phase = read.phase
				handles.note(handle, phase)
			}
		}
		if !time.Now().Before(deadline) {
			return starting()
		}
	}
}

// openAnswer is an open's tool result: the native answer with status
// (opened, starting or the outcome), and for a start in progress its phase
// and handle, then the sentence the agent relays.
func openAnswer(application string, out applications.ActivationResult, handle, phase string) (*mcp.CallToolResult, error) {
	return openResultAnswer(application, applications.OpenResult{Result: out}, handle, phase)
}

// openResultAnswer is openAnswer for an Open answer: an open question that
// outlived the call adds its question id and open handle to the record.
func openResultAnswer(application string, open applications.OpenResult, handle, phase string) (*mcp.CallToolResult, error) {
	out := open.Result
	var record map[string]any
	if err := json.Unmarshal(applications.EncodeActivationResult(&out), &record); err != nil {
		return nil, err
	}
	if open.Question != "" && open.Handle != "" {
		record["question"], record["handle"] = open.Question, open.Handle
	}
	status := out.Outcome.String()
	if out.Outcome == applications.ActivationOutcomeReady {
		status = "opened"
	}
	awaiting := openAwaitingPerson(out)
	if awaiting {
		status = awaitingPermission
	}
	if handle != "" {
		status = "starting"
		record["phase"] = openPhaseWord(phase)
		record["handle"] = handle
	}
	record["status"] = status
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	result, err := appModelResult(raw, out.Outcome != applications.ActivationOutcomeReady)
	if err != nil {
		return nil, err
	}
	// A start in progress is no failure: the agent follows it by handle. A
	// question the person has not answered yet is none either.
	result.IsError = result.IsError && handle == "" && !awaiting
	sentence := appModelOpenResultSentence(application, open)
	if handle != "" {
		app := application
		if out.Title != "" {
			app = out.Title
		}
		arguments, err := json.Marshal(map[string]string{"application": application, "handle": handle})
		if err != nil {
			return nil, err
		}
		sentence = app + " is starting (" + openPhaseWord(phase) + "). To wait for this start, call " + ToolApplicationsOpen + " with " + string(arguments) + ". This asks the person no question."
	}
	result.Content = append(result.Content, &mcp.TextContent{Text: sentence, Annotations: &mcp.Annotations{Audience: []mcp.Role{"assistant"}}})
	return result, nil
}

// describesOpenHandle reports an oa_applications_describe call that names
// open_handle, which DescribeOpen answers.
func describesOpenHandle(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	_, named := fields["open_handle"]
	return named
}

// awaitingPermission is the status of an open whose question the person has
// not answered yet, the word the permission results use for the same state.
const awaitingPermission = "awaiting_permission"

// openAwaitingPerson reports the runtime's not_ready/consent: the wait for
// the person's answer to "Open <app>?" ended before they answered (FAC-M32).
func openAwaitingPerson(out applications.ActivationResult) bool {
	return out.Outcome == applications.ActivationOutcomeNotReady && out.Reason == "consent"
}

func openPhaseWord(phase string) string {
	if word, ok := openPhaseWords[phase]; ok {
		return word
	}
	return "starting"
}
