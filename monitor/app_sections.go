package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/appmodelcall"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	"github.com/openabstractions/abstractions/monitor/win"
)

// An app's declared Panel sections (done/APP-PANEL-DECLARATIONS.md,
// decisions/RULING-2026-11-27-panel-declarations.md rulings 0 to 5, and
// RULING-2026-11-27-adopters-detached.md section 5). The app's kept Panel
// manifest comes from the runtime's person door, operator@1 ReadPanel. The
// Panel renders each section generically on /app/<name> and, for a section
// marked setup, in Setup's card for the app:
//
//   - status: one block per live instance, the context's entities as label
//     and value rows, read with app_read and followed with app_changes;
//   - commands: one block per live instance, a button for each listed
//     command the Panel can fill, called as the bound Panel;
//   - settings: the app's own config keys with their values and locks, read
//     with reader@2 Read and written with editor@2 ReplaceUser;
//   - folders: the box's kept grants from ReadBoxGrants, and Add folder…,
//     which opens the native folder picker and grants the pick through
//     GrantBoxFolder;
//   - agent: the core's Assistant identity group (ruling 2026-11-28
//     adopters-declared-only 2.1).
//
// A commands section's inputs (ruling 2.2 of 2026-11-28) fill one member
// per command: entity draws one button per entity of the section's context
// whose kind is in the command's targets and sends the entity id; folder
// opens the Panel's native folder picker and sends the picked path.
//
// A pane, an unknown kind or anything else the Panel cannot render is
// hidden with one log line. Every app-supplied word is escaped, and nothing
// here names an app.

// Bounds of one rendering.
const (
	appSectionsMax        = 16
	appSectionInstances   = 4
	appSectionButtons     = 16
	appSectionRows        = 32
	appSectionValueRunes  = 80
	appSectionFollowWait  = 20 * time.Second
	appSectionReadBudget  = 5 * time.Second
	appSectionFollowSlack = 5 * time.Second
	// appSectionFollowEvery is the shortest time between two follows of one
	// block, whatever the app's app_changes answers.
	appSectionFollowEvery = time.Second
	// appSectionFollowers bounds the follows this Panel serves at once; one
	// more waits for a follow to end within its own time.
	appSectionFollowers = 32
	// appInstancesKept bounds appInstanceSeen.
	appInstancesKept = 1024
	// appWorkspaceBytes is BoxWorkspace's and GrantBoxFolder's bound.
	appWorkspaceBytes = 1024
)

// appSectionID is the grammar of a section id and a context name (ruling 2).
var appSectionID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// appPanelOperator is the runtime's person door for the app's declarations
// and box folders.
type appPanelOperator interface {
	ReadPanel(application string) (applications.PanelReading, error)
	ReadBoxGrants(application string) (applications.BoxGrants, error)
	GrantBoxFolder(application, workspace, folder string, read bool) (applications.BoxGrants, error)
}

// appPanelDoor reaches operator@1 as appBoxDoor does; a test replaces it.
var appPanelDoor = func(ctx context.Context) (appPanelOperator, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsOperatorClient(panelApplicationsTransport(binding.Transport()).WithContext(ctx)), nil
}

// appConfigExchanger is one config@2 connection.
type appConfigExchanger interface {
	ExchangeFrame(frame []byte) ([]byte, error)
}

// appSettingsTransport is the runtime's config service for one contract; a
// test replaces it.
var appSettingsTransport = func(ctx context.Context, contract string) (appConfigExchanger, error) {
	transport, err := configTransport(ctx, contract)
	if err != nil {
		return nil, err
	}
	return transport.WithContext(ctx), nil
}

// appUnknownMethod reports a runtime older than the method it was asked.
func appUnknownMethod(err error) bool {
	var service *applications.ServiceError
	return errors.As(err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod
}

// appInstanceSeen keeps when this Panel first saw each live instance, so
// blocks read newest first; the runtime lists instances by handle. A read
// drops the app's instances no longer listed, and the whole record clears
// when it would pass appInstancesKept.
var appInstanceSeen = struct {
	sync.Mutex
	first map[string]time.Time
}{first: map[string]time.Time{}}

// appInstancesFirstSeen records app's listed instances and answers when
// each was first seen.
func appInstancesFirstSeen(app string, instances []string) map[string]time.Time {
	appInstanceSeen.Lock()
	defer appInstanceSeen.Unlock()
	prefix := app + "\x00"
	listed := map[string]bool{}
	for _, instance := range instances {
		listed[prefix+instance] = true
	}
	for key := range appInstanceSeen.first {
		if strings.HasPrefix(key, prefix) && !listed[key] {
			delete(appInstanceSeen.first, key)
		}
	}
	if len(appInstanceSeen.first)+len(instances) > appInstancesKept {
		clear(appInstanceSeen.first)
	}
	now := time.Now()
	seen := map[string]time.Time{}
	for _, instance := range instances {
		first, ok := appInstanceSeen.first[prefix+instance]
		if !ok {
			first = now
			appInstanceSeen.first[prefix+instance] = now
		}
		seen[instance] = first
	}
	return seen
}

// appFollowGate spaces the follows of each block by appSectionFollowEvery
// and bounds the follows served at once.
var appFollowGate = struct {
	sync.Mutex
	next    map[string]time.Time
	serving int
	// freed is closed and replaced when a follow ends.
	freed chan struct{}
}{next: map[string]time.Time{}, freed: make(chan struct{})}

// appFollowEnter waits until block may be followed again and a follow place
// is free. ok is false when ctx ends first; done releases the place.
func appFollowEnter(ctx context.Context, block string) (done func(), ok bool) {
	appFollowGate.Lock()
	// A full gate waits for a follow to end within the caller's time; it
	// answers busy only when that time ends first.
	for appFollowGate.serving >= appSectionFollowers {
		freed := appFollowGate.freed
		appFollowGate.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return nil, false
		}
		appFollowGate.Lock()
	}
	now := time.Now()
	for key, at := range appFollowGate.next {
		if now.Sub(at) > time.Minute {
			delete(appFollowGate.next, key)
		}
	}
	at := now
	if next, seen := appFollowGate.next[block]; seen && next.After(now) {
		at = next
	}
	appFollowGate.next[block] = at.Add(appSectionFollowEvery)
	appFollowGate.serving++
	appFollowGate.Unlock()
	done = func() {
		appFollowGate.Lock()
		appFollowGate.serving--
		close(appFollowGate.freed)
		appFollowGate.freed = make(chan struct{})
		appFollowGate.Unlock()
	}
	if wait := time.Until(at); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			done()
			return nil, false
		}
	}
	return done, true
}

// appSectionReads is one rendering's reads, each made once.
type appSectionReads struct {
	ctx      context.Context
	name     string
	door     appPanelOperator
	manifest *registrationwire.PanelManifest

	liveRead  bool
	liveErr   error
	gateway   *applications.ApplicationsClient
	title     string
	kept      *registrationwire.Manifest
	instances []string
	contexts  map[string]*appmodel.ContextPage

	grantsRead bool
	grants     *applications.BoxGrants
	grantsOld  bool

	// key is this Panel's key, which the agent section's link carries, and
	// enrollment reads the app's assistant enrollment once. A rendering
	// without them shows the agent section's link without its state.
	key        string
	enrollment func() *applications.AgentEnrollment
}

// appSectionsOpen reads name's kept Panel manifest. It is nil when the app
// declares no sections or the declaration is unreadable; the latter writes
// one log line.
func appSectionsOpen(ctx context.Context, name string) *appSectionReads {
	reads, _ := appSectionsRead(ctx, name)
	return reads
}

// appSectionsRead is appSectionsOpen for a caller that asks again when the
// declaration could not be read. An app that declares none is no error.
func appSectionsRead(ctx context.Context, name string) (*appSectionReads, error) {
	door, err := appPanelDoor(ctx)
	if err != nil {
		slog.Warn("the Panel sections of {app} are unreadable: {cause}", "component", "app page", "app", name, "cause", err)
		return nil, err
	}
	reading, err := door.ReadPanel(name)
	switch {
	case appUnknownMethod(err):
		slog.Warn("the runtime serves no Panel declarations (ReadPanel answered unknown_method); {app} shows no declared sections", "component", "app page", "app", name)
		return nil, nil
	case err != nil:
		slog.Warn("the Panel sections of {app} are unreadable: {cause}", "component", "app page", "app", name, "cause", err)
		return nil, err
	case reading.Outcome == applications.OutcomeUnknown:
		return nil, nil
	case reading.Outcome != applications.OutcomePage:
		slog.Warn("the Panel sections of {app} are unreadable: {outcome} {reason}", "component", "app page", "app", name, "outcome", reading.Outcome, "reason", reading.Reason)
		return nil, errors.New("the app's page parts could not be read")
	case reading.Manifest == nil || reading.Manifest.Panel == nil || len(reading.Manifest.Panel.Sections) == 0:
		return nil, nil
	}
	return &appSectionReads{ctx: ctx, name: name, door: door, manifest: reading.Manifest, contexts: map[string]*appmodel.ContextPage{}}, nil
}

// section is the declared section id, nil when none is declared.
func (s *appSectionReads) section(id string) *registrationwire.PanelSection {
	for i, sec := range s.manifest.Panel.Sections {
		if i >= appSectionsMax {
			break
		}
		if sec.ID == id {
			return &s.manifest.Panel.Sections[i]
		}
	}
	return nil
}

// setting is the declaration of key, nil when the manifest declares none.
func (s *appSectionReads) setting(key string) *registrationwire.SettingDeclaration {
	for i := range s.manifest.Settings {
		if s.manifest.Settings[i].Key == key {
			return &s.manifest.Settings[i]
		}
	}
	return nil
}

// live reads the app's kept manifest and live instances through the
// gateway as the Panel, newest first.
func (s *appSectionReads) live() error {
	if s.liveRead {
		return s.liveErr
	}
	s.liveRead = true
	transport, err := appStopTransport(s.ctx)
	if err != nil {
		s.liveErr = err
		return err
	}
	s.gateway = applications.NewApplicationsClient(transport)
	page, err := s.gateway.Observe(applications.Query{Application: s.name, Limit: 1})
	if err == nil && page.Outcome != applications.OutcomePage {
		err = errors.New("the registry answered " + page.Outcome.String() + " " + page.Reason)
	}
	if err != nil {
		s.liveErr = err
		return err
	}
	s.title = s.name
	for i := range page.Registrations {
		manifest, reading, ok := nativeApplicationFacet(&page.Registrations[i], s.name)
		if !ok {
			continue
		}
		s.kept = manifest
		if title := shownAppTitle(s.name, manifest.Title, ""); title != "" {
			s.title = title
		}
		if reading != nil {
			for _, instance := range reading.Instances {
				s.instances = append(s.instances, instance.Instance)
			}
		}
		break
	}
	seen := appInstancesFirstSeen(s.name, s.instances)
	sort.SliceStable(s.instances, func(i, j int) bool { return seen[s.instances[i]].After(seen[s.instances[j]]) })
	return nil
}

// call calls one tool on instance as the Panel with a fresh outer key, at
// the revision the page showed when it names one.
func (s *appSectionReads) call(instance, tool, arguments, context, revision string) (applications.CallResult, error) {
	return s.send(appmodel.GatewayCall{Application: s.name, Instance: instance, Tool: tool, Arguments: appmodel.Raw(arguments), Context: context, ExpectedRevision: revision})
}

// read sends one of the page's own reads. It requires the read permit, so
// showing a page never raises a question.
func (s *appSectionReads) read(instance, tool, arguments string) (applications.CallResult, error) {
	required := true
	return s.send(appmodel.GatewayCall{Application: s.name, Instance: instance, Tool: tool, Arguments: appmodel.Raw(arguments), RequireReadPermit: &required})
}

func (s *appSectionReads) send(call appmodel.GatewayCall) (applications.CallResult, error) {
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return applications.CallResult{}, err
	}
	return s.gateway.Call(key, call)
}

// errAppReadOff is a page read the person's permissions refuse.
var errAppReadOff = errors.New("reading the app is turned off in Permissions")

// unreadable is the page's line for a read that failed with err.
func (s *appSectionReads) unreadable(err error, otherwise string) string {
	if errors.Is(err, errAppReadOff) {
		title := s.title
		if title == "" {
			title = s.name
		}
		return "Reading " + title + " is turned off in Permissions."
	}
	return otherwise
}

// contextOf is the entry instance publishes for the context named name,
// nil when it publishes none.
func (s *appSectionReads) contextOf(instance, name string) (*appmodel.ContextEntry, error) {
	page, ok := s.contexts[instance]
	if !ok {
		result, err := s.read(instance, "app_contexts", "{}")
		switch {
		case err != nil:
		case result.Outcome != applications.OutcomeApplied || result.Answer == nil || result.Answer.Contexts == nil:
			err = errors.New("app_contexts answered " + result.Outcome.String() + " " + result.Reason)
		case result.Answer.Contexts.Outcome == appmodel.ReadingOutcomeNotPermitted:
			err = errAppReadOff
		case result.Answer.Contexts.Outcome != appmodel.ReadingOutcomePage:
			err = errors.New("app_contexts answered " + result.Answer.Contexts.Outcome.String() + " " + result.Answer.Contexts.Reason)
		default:
			page = result.Answer.Contexts
		}
		if err != nil {
			return nil, err
		}
		s.contexts[instance] = page
	}
	for i := range page.Contexts {
		if page.Contexts[i].Context.Context == name {
			return &page.Contexts[i], nil
		}
	}
	return nil, nil
}

// snapshot reads the first page of a context.
func (s *appSectionReads) snapshot(ref appmodel.ContextRef) (*appmodel.ContextSnapshot, error) {
	request := appmodel.ReadRequest{Context: ref, Limit: appSectionRows}
	result, err := s.read(ref.Instance, "app_read", string(appmodel.EncodeReadRequestAt(&request, 0)))
	switch {
	case err != nil:
		return nil, err
	case result.Outcome != applications.OutcomeApplied || result.Answer == nil || result.Answer.Snapshot == nil:
		return nil, errors.New("app_read answered " + result.Outcome.String() + " " + result.Reason)
	case result.Answer.Snapshot.Outcome == appmodel.ReadingOutcomeNotPermitted:
		return nil, errAppReadOff
	case result.Answer.Snapshot.Outcome != appmodel.ReadingOutcomePage:
		return nil, errors.New("app_read answered " + result.Answer.Snapshot.Outcome.String() + " " + result.Answer.Snapshot.Reason)
	}
	return result.Answer.Snapshot, nil
}

// appSectionsPlace is where a section shows: the app page or Setup's card.
type appSectionsPlace string

const (
	appSectionsOnPage  appSectionsPlace = "page"
	appSectionsInSetup appSectionsPlace = "setup"
)

// groupID is the section's element id in place. Setup holds several apps'
// sections; a dot, which neither an app name nor a section id holds,
// separates the two, and every element id inside the section adds "-" and a
// number to it.
func (s *appSectionReads) groupID(sec *registrationwire.PanelSection, place appSectionsPlace) string {
	if place == appSectionsInSetup {
		return "setup-section-" + s.name + "." + sec.ID
	}
	return "app-section-" + sec.ID
}

// renderAll renders every section place shows, in manifest order.
func (s *appSectionReads) renderAll(place appSectionsPlace) string {
	var out strings.Builder
	for i := range s.manifest.Panel.Sections {
		if i >= appSectionsMax {
			slog.Info("{app} declares more than {app_sections_max} Panel sections; the rest are hidden", "component", "app page", "app", s.name, "app_sections_max", appSectionsMax)
			break
		}
		sec := &s.manifest.Panel.Sections[i]
		if place == appSectionsInSetup && !sec.Setup {
			continue
		}
		out.WriteString(s.render(sec, place))
	}
	return out.String()
}

// render is one section, "" when it is hidden.
func (s *appSectionReads) render(sec *registrationwire.PanelSection, place appSectionsPlace) string {
	if !appSectionID.MatchString(sec.ID) || strings.TrimSpace(sec.Title) == "" {
		slog.Info("{app}'s Panel section {id} is hidden: its id or title is malformed", "component", "app page", "app", s.name, "id", sec.ID)
		return ""
	}
	id := s.groupID(sec, place)
	var body string
	refresh := false
	switch sec.Kind {
	case registrationwire.PanelSectionKindStatus:
		body, refresh = s.instanceBlocks(sec, id, s.statusBlock)
		// A block that cannot be followed rereads with its section.
		refresh = refresh || body != "" && strings.Count(body, "data-oa-block") != strings.Count(body, "data-oa-follow")
	case registrationwire.PanelSectionKindCommands:
		body, refresh = s.instanceBlocks(sec, id, s.commandsBlock)
	case registrationwire.PanelSectionKindSettings:
		body = s.settingsBody(sec, id)
	case registrationwire.PanelSectionKindFolders:
		body = s.foldersBody(id)
	case registrationwire.PanelSectionKindPane:
		slog.Info("{app}'s Panel section {id} is a pane, which this Panel does not host yet; it is hidden", "component", "app page", "app", s.name, "id", sec.ID)
		return ""
	case registrationwire.PanelSectionKindAgent:
		return s.agentGroup(sec, id, place)
	default:
		slog.Info("{app}'s Panel section {id} has a kind this Panel does not know ({kind}); it is hidden", "component", "app page", "app", s.name, "id", sec.ID, "kind", string(sec.Kind))
		return ""
	}
	if body == "" {
		return ""
	}
	e := html.EscapeString
	marks := ` data-oa-section="` + e(sec.ID) + `" data-oa-app="` + e(s.name) + `" data-oa-place="` + string(place) + `"`
	if refresh {
		marks += ` data-oa-refresh`
	}
	return `<section id="` + e(id) + `" class="oa-group"` + marks + `><h2>` + e(sec.Title) + `</h2>` + body + `</section>`
}

// agentGroup is an agent section: the core's Assistant identity group, with
// the core's own words, at the section's place in the manifest. Only the
// first agent section renders, and one with a member the kind does not use
// is hidden; registration refuses both.
func (s *appSectionReads) agentGroup(sec *registrationwire.PanelSection, id string, place appSectionsPlace) string {
	first := slices.IndexFunc(s.manifest.Panel.Sections, func(x registrationwire.PanelSection) bool { return x.Kind == registrationwire.PanelSectionKindAgent })
	if first < 0 || s.manifest.Panel.Sections[first].ID != sec.ID || sec.Context != "" || len(sec.Keys) > 0 || sec.Pane != nil || len(sec.Inputs) > 0 {
		slog.Info("{app}'s Panel section {id} is a second agent section or names a member an agent section does not use; it is hidden", "component", "app page", "app", s.name, "id", sec.ID)
		return ""
	}
	// An agent's identity follows Turn on on its page; the section draws
	// only the tested-version line.
	if line := s.testedLine(); line != "" && place != appSectionsOnPage {
		return `<section id="` + html.EscapeString(id) + `" class="oa-group"><p class="oa-caption">` + html.EscapeString(line) + `</p></section>`
	}
	return ""
}

// testedLine is the agent section's line for a host version outside the
// declared tested range, or empty. The integration publishes the version as property host_version of
// entity host in its connection context; the newest live instance answers.
// A version no instance answered for shows no line; a failed read writes one
// log line.
func (s *appSectionReads) testedLine() string {
	if s.manifest.AgentHost == nil || s.manifest.AgentHost.Tested == nil {
		return ""
	}
	tested := s.manifest.AgentHost.Tested
	version, answered, err := s.hostVersion()
	if err != nil {
		slog.Warn("the host version of {app} is unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
	}
	if !answered || manifest.InTested(tested, version) {
		return ""
	}
	has, title := "an unknown version", s.title
	if version != "" {
		has = version
	}
	if title == "" {
		title = s.name
	}
	return "Tested with " + title + " " + tested.Lowest + " to " + tested.Highest + ". This PC has " + has + "."
}

// hostVersion reads the host_version the newest live instance publishes,
// empty when it publishes none. answered is false when no instance runs or
// the read failed.
func (s *appSectionReads) hostVersion() (version string, answered bool, err error) {
	if err := s.live(); err != nil {
		return "", false, err
	}
	if len(s.instances) == 0 {
		return "", false, nil
	}
	entry, err := s.contextOf(s.instances[0], "connection")
	if err != nil || entry == nil {
		return "", err == nil, err
	}
	entities, err := s.entities(entry)
	if err != nil {
		return "", false, err
	}
	for _, entity := range entities {
		if entity.ID != "host" {
			continue
		}
		var properties map[string]json.RawMessage
		if json.Unmarshal([]byte(entity.Properties), &properties) != nil || json.Unmarshal(properties["host_version"], &version) != nil {
			return "", true, errors.New("host_version is not a string")
		}
		return version, true, nil
	}
	return "", true, nil
}

// instanceBlocks is one block per live instance, newest first, at most
// appSectionInstances, then a line counting the rest. refresh is true when
// the section has nothing live to follow and rereads itself.
func (s *appSectionReads) instanceBlocks(sec *registrationwire.PanelSection, id string, block func(*registrationwire.PanelSection, string, string, string) string) (string, bool) {
	if sec.Kind == registrationwire.PanelSectionKindStatus && sec.Context == "" || sec.Context != "" && !appSectionID.MatchString(sec.Context) {
		slog.Info("{app}'s Panel section {id} names no readable context; it is hidden", "component", "app page", "app", s.name, "id", sec.ID)
		return "", false
	}
	if err := s.live(); err != nil {
		slog.Warn("the instances of {app} are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
		return oaEmpty("This is unavailable right now."), true
	}
	if len(s.instances) == 0 {
		return oaEmpty(s.title + " is not running."), true
	}
	var out strings.Builder
	for i, instance := range s.instances {
		if i == appSectionInstances {
			rest := len(s.instances) - appSectionInstances
			if rest == 1 {
				out.WriteString(oaEmpty("1 more is running."))
			} else {
				out.WriteString(oaEmpty(strconv.Itoa(rest) + " more are running."))
			}
			break
		}
		heading := ""
		if len(s.instances) > 1 {
			heading = "Instance " + strconv.Itoa(i+1)
		}
		out.WriteString(block(sec, instance, heading, id+"-"+strconv.Itoa(i+1)))
	}
	return out.String(), false
}

// blockHead is a block's heading when several instances run: heading and
// the context's own title.
func blockHead(entry *appmodel.ContextEntry, heading string) string {
	if entry != nil && strings.TrimSpace(entry.Title) != "" && heading != "" {
		heading += " · " + entry.Title
	}
	if heading == "" {
		return ""
	}
	return `<h3>` + html.EscapeString(heading) + `</h3>`
}

// statusBlock is one instance's rows of the section's context.
func (s *appSectionReads) statusBlock(sec *registrationwire.PanelSection, instance, heading, id string) string {
	entry, err := s.contextOf(instance, sec.Context)
	if err != nil {
		slog.Warn("{app}'s contexts are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
		return `<div data-oa-block>` + blockHead(nil, heading) + oaEmpty(s.unreadable(err, "This is unavailable right now.")) + `</div>`
	}
	if entry == nil {
		slog.Info("an instance of {app} does not publish the context {context} of its section {id}", "component", "app page", "app", s.name, "context", sec.Context, "id", sec.ID)
		return `<div data-oa-block>` + blockHead(nil, heading) + oaEmpty("It does not show this right now.") + `</div>`
	}
	snapshot, err := s.snapshot(entry.Context)
	if err != nil {
		slog.Warn("{app}'s context {context} is unreadable: {cause}", "component", "app page", "app", s.name, "context", sec.Context, "cause", err)
		return `<div data-oa-block>` + blockHead(entry, heading) + oaEmpty(s.unreadable(err, "This is unavailable right now.")) + `</div>`
	}
	e := html.EscapeString
	return `<div data-oa-block id="` + e(id) + `" data-oa-follow data-oa-instance="` + e(instance) + `" data-oa-context="` + e(entry.Context.Context) + `" data-oa-epoch="` + e(entry.Context.Epoch) + `" data-oa-revision="` + e(snapshot.Revision) + `">` +
		blockHead(entry, heading) + `<div data-oa-rows>` + appStatusRows(snapshot) + `</div></div>`
}

// appStatusRows are a snapshot's entities as label and value rows.
func appStatusRows(snapshot *appmodel.ContextSnapshot) string {
	if len(snapshot.Entities) == 0 {
		return oaEmpty("Nothing to show yet.")
	}
	var out strings.Builder
	for i, entity := range snapshot.Entities {
		if i == appSectionRows {
			break
		}
		label := strings.TrimSpace(entity.Label)
		if label == "" {
			label = entity.Kind
		}
		value := appEntityValue(entity.Properties)
		control := ""
		if value != "" {
			control = `<span>` + html.EscapeString(value) + `</span>`
		}
		out.WriteString(oaRow(label, "", control, ""))
	}
	return out.String()
}

// appEntityValue is a short value from an entity's properties: the member
// named value, status, state or text, else the first scalar member by name.
func appEntityValue(properties string) string {
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(properties), &object) != nil {
		return ""
	}
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, preferred := range []string{"text", "state", "status", "value"} {
		if _, ok := object[preferred]; ok {
			names = append([]string{preferred}, names...)
		}
	}
	for _, name := range names {
		var scalar any
		if json.Unmarshal(object[name], &scalar) != nil {
			continue
		}
		text := ""
		switch v := scalar.(type) {
		case string:
			text = v
		case float64:
			text = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			text = "No"
			if v {
				text = "Yes"
			}
		default:
			continue
		}
		text = strings.Join(strings.Fields(text), " ")
		if utf8.RuneCountInString(text) > appSectionValueRunes {
			text = string([]rune(text)[:appSectionValueRunes-1]) + "…"
		}
		return text
	}
	return ""
}

// commandsBlock is one instance's buttons.
func (s *appSectionReads) commandsBlock(sec *registrationwire.PanelSection, instance, heading, id string) string {
	var entry *appmodel.ContextEntry
	if sec.Context != "" {
		found, err := s.contextOf(instance, sec.Context)
		if err != nil {
			slog.Warn("{app}'s contexts are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
			return `<div data-oa-block>` + blockHead(nil, heading) + oaEmpty(s.unreadable(err, "Its commands are unavailable right now.")) + `</div>`
		}
		if found == nil {
			slog.Info("an instance of {app} does not publish the context {context} of its section {id}", "component", "app page", "app", s.name, "context", sec.Context, "id", sec.ID)
			return `<div data-oa-block>` + blockHead(nil, heading) + oaEmpty("It does not show this right now.") + `</div>`
		}
		entry = found
	}
	buttons, err := s.buttons(sec, instance)
	if err != nil {
		slog.Warn("{app}'s commands are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
		return `<div data-oa-block>` + blockHead(entry, heading) + oaEmpty(s.unreadable(err, "Its commands are unavailable right now.")) + `</div>`
	}
	if len(buttons) == 0 {
		return `<div data-oa-block>` + blockHead(entry, heading) + oaEmpty("Nothing to run right now.") + `</div>`
	}
	e := html.EscapeString
	status := id + "-status"
	command := func(b appSectionButton, extra, status, label string) string {
		return `<button type="button" data-oa-command="` + e(b.Name) + `" data-oa-instance="` + e(instance) + `"` + extra + ` data-status="` + e(status) + `">` + e(label) + `</button>`
	}
	var controls, rows strings.Builder
	var entities []appmodel.Entity
	var entitiesErr error
	entitiesRead := false
	for n, b := range buttons {
		switch {
		case b.input == nil:
			controls.WriteString(command(b, "", status, b.Title))
		case b.input.Source == registrationwire.PanelInputSourceFolder:
			controls.WriteString(command(b, ` data-oa-pick-folder`, status, b.Title+"…"))
		default:
			if !entitiesRead {
				entitiesRead = true
				entities, entitiesErr = s.entities(entry)
				if entitiesErr != nil {
					slog.Warn("{app}'s context {context} is unreadable: {cause}", "component", "app page", "app", s.name, "context", sec.Context, "cause", entitiesErr)
				}
			}
			if entitiesErr != nil {
				rows.WriteString(oaRow(b.Title, "Unavailable right now.", "", ""))
				continue
			}
			picks := appSectionEntities(entities, b.Targets)
			if len(picks) == 0 {
				rows.WriteString(oaRow(b.Title, "None right now.", "", ""))
				continue
			}
			rowStatus := id + "-" + strconv.Itoa(n+1) + "-status"
			var choices strings.Builder
			for _, entity := range picks {
				choices.WriteString(command(b, ` data-oa-entity="`+e(entity.ID)+`"`, rowStatus, appEntityLabel(entity)))
			}
			rows.WriteString(oaRow(b.Title, "", choices.String(), rowStatus))
		}
	}
	// A block drawn from a context carries the revision it shows; a press
	// sends it, so the command runs only on what the person saw.
	drawn := ""
	if shown := s.shownContext(sec, instance, entry); shown != nil {
		drawn = ` data-oa-context="` + e(shown.Context.Context) + `" data-oa-epoch="` + e(shown.Context.Epoch) + `" data-oa-revision="` + e(shown.Revision) + `"`
	}
	out := `<div data-oa-block` + drawn + `>` + blockHead(entry, heading) + rows.String()
	if controls.Len() > 0 {
		out += `<div class="oa-row"><div class="oa-row-control">` + controls.String() + `</div>` + oaStatusLine(status, false) + `</div>`
	}
	return out + `</div>`
}

// entities are the entities of entry's context, the first page app_read
// answers.
func (s *appSectionReads) entities(entry *appmodel.ContextEntry) ([]appmodel.Entity, error) {
	if entry == nil {
		return nil, errors.New("the section names no context")
	}
	snapshot, err := s.snapshot(entry.Context)
	if err != nil {
		return nil, err
	}
	return snapshot.Entities, nil
}

// appSectionEntities are the entities an entity input offers: those whose
// kind is in targets, at most appSectionButtons, in the context's order.
func appSectionEntities(entities []appmodel.Entity, targets []string) []appmodel.Entity {
	var out []appmodel.Entity
	for _, entity := range entities {
		if len(out) == appSectionButtons {
			break
		}
		if entity.ID != "" && slices.Contains(targets, entity.Kind) {
			out = append(out, entity)
		}
	}
	return out
}

// appEntityLabel is an entity's button label: its label, else its id.
func appEntityLabel(entity appmodel.Entity) string {
	if label := strings.TrimSpace(entity.Label); label != "" {
		return label
	}
	return entity.ID
}

// appSectionButton is one command a commands block offers: one the Panel
// fills alone, or one whose input member the person's choice fills.
type appSectionButton struct {
	appmodel.CommandSpec
	input *registrationwire.PanelInput
}

// appSectionInput is the section's input for command, nil when it declares
// none.
func appSectionInput(sec *registrationwire.PanelSection, command string) *registrationwire.PanelInput {
	for i := range sec.Inputs {
		if sec.Inputs[i].Command == command {
			return &sec.Inputs[i]
		}
	}
	return nil
}

// buttons are the commands instance lists that the Panel can fill, in the
// kept manifest's order, at most appSectionButtons. A section that lists
// its commands keeps only those, in the list's order. A command the section
// names in its inputs needs its live input_schema to hold the input's member
// as a required string and every other required member fillable. Each
// hidden command writes one log line.
func (s *appSectionReads) buttons(sec *registrationwire.PanelSection, instance string) ([]appSectionButton, error) {
	listed, err := s.gateway.Commands(appmodel.CommandsQuery{Application: s.name, Instance: instance})
	if err == nil && listed.Answer != nil && listed.Answer.Outcome == appmodel.ReadingOutcomeNotPermitted {
		err = errAppReadOff
	}
	if err == nil && (listed.Outcome != applications.OutcomePage || listed.Answer == nil || listed.Answer.Outcome != appmodel.ReadingOutcomePage) {
		err = errors.New("the app connection answered " + listed.Outcome.String() + " " + listed.Reason)
	}
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	stop := ""
	if s.kept != nil {
		for i, declared := range s.kept.Offers.Commands {
			order[declared.Name] = i
		}
		stop = appStarterStop(s.kept)
	}
	commands := slices.Clone(listed.Answer.Commands)
	if len(sec.Commands) > 0 {
		// A section that lists its commands shows only those, in its order
		// (ruling 2026-11-28 adopters-declared-only amendment B).
		commands = slices.DeleteFunc(commands, func(c appmodel.CommandSpec) bool { return !slices.Contains(sec.Commands, c.Name) })
		clear(order)
		for i, name := range sec.Commands {
			order[name] = i
		}
	}
	sort.SliceStable(commands, func(i, j int) bool { return order[commands[i].Name] < order[commands[j].Name] })
	var out []appSectionButton
	for _, command := range commands {
		input := appSectionInput(sec, command.Name)
		why := ""
		switch {
		case command.Class == appmodel.CommandClassPropose:
			why = "it only proposes"
		case command.Name == stop:
			why = "it is the starter's stop, which the Running group offers"
		case strings.TrimSpace(command.Title) == "":
			why = "it has no title"
		case len(out) == appSectionButtons:
			why = "the section already shows " + strconv.Itoa(appSectionButtons) + " buttons"
		case input != nil && input.Source != registrationwire.PanelInputSourceEntity && input.Source != registrationwire.PanelInputSourceFolder:
			why = "its input comes from a source this Panel does not know (" + string(input.Source) + ")"
		case input != nil && input.Source == registrationwire.PanelInputSourceEntity && sec.Context == "":
			why = "its entity input has no context"
		case input != nil:
			if _, ok := appSectionFill(command.InputSchema, input.Member); !ok {
				why = "its input schema lacks " + input.Member + " as a required string, or asks for a value the Panel cannot choose"
			}
		default:
			if _, ok := appSectionArguments(command.InputSchema); !ok {
				why = "it asks for a value the Panel cannot choose"
			}
		}
		if why != "" {
			slog.Info("{app}'s command {command} has no button: {why}", "component", "app page", "app", s.name, "command", command.Name, "why", why)
			continue
		}
		out = append(out, appSectionButton{CommandSpec: command, input: input})
	}
	return out, nil
}

// appSectionFill fills each member a command's input_schema requires with
// its const or the one member of its enum, and leaves every optional member
// out (ruling 5). member, when not empty, is the member the person's choice
// fills: it must be required and of type string, and it is left for the
// caller. ok is false when another required member allows more than one
// value.
func appSectionFill(schema, member string) (map[string]json.RawMessage, bool) {
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type  json.RawMessage   `json:"type"`
			Const *json.RawMessage  `json:"const"`
			Enum  []json.RawMessage `json:"enum"`
		} `json:"properties"`
	}
	if json.Unmarshal([]byte(schema), &s) != nil {
		return nil, false
	}
	if member != "" {
		var kind string
		if !slices.Contains(s.Required, member) || json.Unmarshal(s.Properties[member].Type, &kind) != nil || kind != "string" {
			return nil, false
		}
	}
	arguments := map[string]json.RawMessage{}
	for _, required := range s.Required {
		property := s.Properties[required]
		switch {
		case required == member:
		case property.Const != nil:
			arguments[required] = *property.Const
		case len(property.Enum) == 1:
			arguments[required] = property.Enum[0]
		default:
			return nil, false
		}
	}
	return arguments, true
}

// appSectionArguments is a command's arguments when the Panel fills them
// alone; ok is false when it cannot, or when the result fails the gateway's
// own check.
func appSectionArguments(schema string) (string, bool) {
	return appSectionInputArguments(schema, "", "")
}

// appSectionInputArguments is a command's arguments with member set to
// value, the person's choice; ok is false when the schema cannot take it.
func appSectionInputArguments(schema, member, value string) (string, bool) {
	arguments, ok := appSectionFill(schema, member)
	if !ok {
		return "", false
	}
	if member != "" {
		raw, err := json.Marshal(value)
		if err != nil {
			return "", false
		}
		arguments[member] = raw
	}
	raw, err := json.Marshal(arguments)
	if err != nil || appmodelcall.Check(schema, &appmodel.GatewayCall{Arguments: appmodel.Raw(raw)}) != "" {
		return "", false
	}
	return string(raw), true
}

// appSettingRead is one key's reading: its value, else the declared
// default, and whether it is locked or unreadable.
type appSettingRead struct {
	value      wire.Value
	locked     bool
	unreadable bool
}

// appSettingKind is config's ValueKind for a declared kind.
func appSettingKind(kind registrationwire.SettingKind) (wire.ValueKind, bool) {
	switch kind {
	case registrationwire.SettingKindBoolean:
		return wire.ValueKindBoolean, true
	case registrationwire.SettingKindInteger:
		return wire.ValueKindInteger, true
	case registrationwire.SettingKindBytes:
		return wire.ValueKindBytes, true
	case registrationwire.SettingKindDuration:
		return wire.ValueKindDuration, true
	case registrationwire.SettingKindText:
		return wire.ValueKindText, true
	case registrationwire.SettingKindChoice:
		return wire.ValueKindChoice, true
	}
	return 0, false
}

// appSettingDefault is the declared default as a config value.
func appSettingDefault(d *registrationwire.SettingDeclaration) wire.Value {
	kind, _ := appSettingKind(d.Kind)
	v := wire.Value{Kind: kind}
	number := int64(0)
	if d.DefaultNumber != nil {
		number = *d.DefaultNumber
	}
	switch kind {
	case wire.ValueKindBoolean:
		v.Boolean = d.DefaultBoolean
	case wire.ValueKindInteger:
		v.Integer = number
	case wire.ValueKindBytes:
		v.Bytes = number
	case wire.ValueKindDuration:
		v.DurationMs = number
	case wire.ValueKindText:
		v.Text = d.DefaultText
	case wire.ValueKindChoice:
		v.Choice = d.DefaultText
	}
	return v
}

// appSettingsRead reads keys through reader@2. A key config does not
// serve reads its declared default, unreadable, with one log line.
func appSettingsRead(ctx context.Context, app string, decls []*registrationwire.SettingDeclaration) (map[string]appSettingRead, error) {
	transport, err := appSettingsTransport(ctx, (&wire.ConfigReaderV2Dispatcher{}).ServiceContract())
	if err != nil {
		return nil, err
	}
	names := make([]string, len(decls))
	for i, d := range decls {
		names[i] = d.Key
	}
	result, err := wire.NewConfigReaderV2Client(transport).Read(names)
	if err != nil {
		return nil, err
	}
	if result.Outcome != wire.ReadOutcomeRead {
		return nil, errors.New("settings answered " + result.Outcome.String())
	}
	entries := map[string]wire.Entry{}
	for _, entry := range result.Entries {
		entries[entry.Key] = entry
	}
	out := map[string]appSettingRead{}
	for _, d := range decls {
		read := appSettingRead{value: appSettingDefault(d)}
		entry, ok := entries[d.Key]
		switch {
		case !ok:
			slog.Info("settings does not serve {app}'s setting {setting}; it shows its default", "component", "app page", "app", app, "setting", d.Key)
			read.unreadable = true
		case entry.Value != nil && entry.Value.Kind == read.value.Kind:
			read.value = *entry.Value
		case entry.Value != nil:
			slog.Info("settings serves {app}'s setting {setting} as {kind}; it shows its default", "component", "app page", "app", app, "setting", d.Key, "kind", entry.Value.Kind)
			read.unreadable = true
		}
		read.locked = ok && entry.Origin.State == wire.KeyStateLocked
		out[d.Key] = read
	}
	return out, nil
}

// settingsBody is the section's keys, each a row with its control.
func (s *appSectionReads) settingsBody(sec *registrationwire.PanelSection, id string) string {
	var decls []*registrationwire.SettingDeclaration
	for _, key := range sec.Keys {
		d := s.setting(key)
		if d == nil {
			slog.Info("{app}'s Panel section {id} names the undeclared setting {setting}; it is hidden", "component", "app page", "app", s.name, "id", sec.ID, "setting", key)
			continue
		}
		if _, ok := appSettingKind(d.Kind); !ok || strings.TrimSpace(d.Description) == "" {
			slog.Info("{app}'s setting {setting} has a kind this Panel does not know ({kind}); it is hidden", "component", "app page", "app", s.name, "setting", key, "kind", string(d.Kind))
			continue
		}
		decls = append(decls, d)
	}
	if len(decls) == 0 {
		slog.Info("{app}'s Panel section {id} has no setting this Panel can show; it is hidden", "component", "app page", "app", s.name, "id", sec.ID)
		return ""
	}
	reads, err := appSettingsRead(s.ctx, s.name, decls)
	if err != nil {
		slog.Warn("{app}'s settings are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
		return oaEmpty("These settings are unavailable right now.")
	}
	var out strings.Builder
	for i, d := range decls {
		read := reads[d.Key]
		caption := ""
		switch {
		case read.locked:
			caption = "Set by your administrator."
		case read.unreadable:
			caption = "Unavailable right now."
		}
		if d.Kind == registrationwire.SettingKindDuration && caption == "" {
			caption = "In seconds."
		}
		status := id + "-" + strconv.Itoa(i+1) + "-status"
		out.WriteString(oaRow(d.Description, caption, appSettingControl(d, read, status), status))
	}
	return out.String()
}

// appSettingControl is a key's control showing its value.
func appSettingControl(d *registrationwire.SettingDeclaration, read appSettingRead, status string) string {
	e := html.EscapeString
	attrs := ` data-oa-setting="` + e(d.Key) + `" data-status="` + e(status) + `" aria-label="` + e(d.Description) + `"`
	if read.locked || read.unreadable {
		attrs += ` disabled`
	}
	bounds := ""
	if d.Minimum != nil && d.Maximum != nil {
		low, high := strconv.FormatInt(*d.Minimum, 10), strconv.FormatInt(*d.Maximum, 10)
		if d.Kind == registrationwire.SettingKindDuration {
			low, high = appSeconds(*d.Minimum), appSeconds(*d.Maximum)
		}
		bounds = ` min="` + low + `" max="` + high + `"`
	}
	v := read.value
	switch v.Kind {
	case wire.ValueKindBoolean:
		checked := ""
		if v.Boolean {
			checked = " checked"
		}
		return `<input type="checkbox" class="switch"` + attrs + checked + `>`
	case wire.ValueKindInteger:
		return `<input type="number" step="1"` + bounds + ` value="` + strconv.FormatInt(v.Integer, 10) + `"` + attrs + `>`
	case wire.ValueKindBytes:
		return `<input type="number" step="1"` + bounds + ` value="` + strconv.FormatInt(v.Bytes, 10) + `"` + attrs + `>`
	case wire.ValueKindDuration:
		return `<input type="number" step="any"` + bounds + ` value="` + appSeconds(v.DurationMs) + `"` + attrs + `>`
	case wire.ValueKindChoice:
		var options strings.Builder
		for _, choice := range d.Choices {
			selected := ""
			if choice == v.Choice {
				selected = " selected"
			}
			options.WriteString(`<option value="` + e(choice) + `"` + selected + `>` + e(choice) + `</option>`)
		}
		return `<select` + attrs + `>` + options.String() + `</select>`
	}
	return `<input type="text" value="` + e(v.Text) + `"` + attrs + `>`
}

// appSeconds is a duration in milliseconds as seconds.
func appSeconds(ms int64) string {
	return strconv.FormatFloat(float64(ms)/1000, 'f', -1, 64)
}

// appSettingJSON is a value as the page's control holds it.
func appSettingJSON(v wire.Value) any {
	switch v.Kind {
	case wire.ValueKindBoolean:
		return v.Boolean
	case wire.ValueKindInteger:
		return v.Integer
	case wire.ValueKindBytes:
		return v.Bytes
	case wire.ValueKindDuration:
		return float64(v.DurationMs) / 1000
	case wire.ValueKindChoice:
		return v.Choice
	}
	return v.Text
}

// appSettingValue is the page's value for d as a config value.
func appSettingValue(d *registrationwire.SettingDeclaration, raw json.RawMessage) (wire.Value, bool) {
	kind, ok := appSettingKind(d.Kind)
	if !ok {
		return wire.Value{}, false
	}
	v := wire.Value{Kind: kind}
	switch kind {
	case wire.ValueKindBoolean:
		return v, json.Unmarshal(raw, &v.Boolean) == nil
	case wire.ValueKindText:
		return v, json.Unmarshal(raw, &v.Text) == nil
	case wire.ValueKindChoice:
		return v, json.Unmarshal(raw, &v.Choice) == nil
	}
	var number float64
	if json.Unmarshal(raw, &number) != nil || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > 1<<52 {
		return v, false
	}
	switch kind {
	case wire.ValueKindDuration:
		v.DurationMs = int64(math.Round(number * 1000))
	case wire.ValueKindInteger:
		v.Integer = int64(number)
		return v, float64(v.Integer) == number
	case wire.ValueKindBytes:
		v.Bytes = int64(number)
		return v, float64(v.Bytes) == number
	}
	return v, true
}

// readGrants reads the app's box grants once.
func (s *appSectionReads) readGrants() *applications.BoxGrants {
	if s.grantsRead {
		return s.grants
	}
	s.grantsRead = true
	app := appBoxName(s.name)
	if app == "" {
		s.grants = &applications.BoxGrants{Outcome: applications.OutcomePage, Application: s.name}
		return s.grants
	}
	grants, err := s.door.ReadBoxGrants(app)
	switch {
	case appUnknownMethod(err):
		slog.Warn("the runtime serves no box grants (ReadBoxGrants answered unknown_method); {app}'s folders are hidden", "component", "app page", "app", s.name)
		s.grantsOld = true
	case err != nil:
		slog.Warn("{app}'s folders are unreadable: {cause}", "component", "app page", "app", s.name, "cause", err)
	case grants.Outcome != applications.OutcomePage && grants.Outcome != applications.OutcomeApplied:
		slog.Warn("{app}'s folders are unreadable: {outcome} {reason}", "component", "app page", "app", s.name, "outcome", grants.Outcome, "reason", grants.Reason)
	default:
		s.grants = &grants
	}
	return s.grants
}

// foldersBody is the box's workspaces with their kept grants and Add
// folder….
func (s *appSectionReads) foldersBody(id string) string {
	grants := s.readGrants()
	if s.grantsOld {
		return ""
	}
	return appFoldersBody(grants, id)
}

// appFoldersBody renders grants; nil reads unavailable.
func appFoldersBody(grants *applications.BoxGrants, id string) string {
	if grants == nil {
		return oaEmpty("Its folders are unavailable right now.")
	}
	if len(grants.Workspaces) == 0 {
		return oaEmpty("It does not run in a box, so it needs no folders here.")
	}
	e := html.EscapeString
	var out strings.Builder
	for i, workspace := range grants.Workspaces {
		if len(grants.Workspaces) > 1 {
			out.WriteString(`<h3>` + e(workspace.Workspace) + `</h3>`)
		}
		if len(workspace.Grants) == 0 {
			out.WriteString(oaEmpty("No folders yet."))
		}
		for _, grant := range workspace.Grants {
			access := "Read and change"
			if grant.Read {
				access = "Read and run"
			}
			if grant.Picked {
				access += " · Picked by you"
			}
			out.WriteString(`<div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" title="` + e(grant.Folder) + `">` + e(appFolderName(grant.Folder)) + `</span><span class="oa-row-caption">` + e(access) + `</span></div></div>`)
		}
		status := id + "-" + strconv.Itoa(i+1) + "-status"
		control := `<select data-oa-folder-access aria-label="Access"><option value="read" selected>Read and run</option><option value="change">Read and change</option></select>` +
			`<button type="button" data-oa-folder-add data-oa-workspace="` + e(workspace.Workspace) + `" data-status="` + e(status) + `">Add folder…</button>`
		out.WriteString(oaRow("Give it a folder", "", control, status))
	}
	if grants.Omitted > 0 {
		out.WriteString(oaEmpty(strconv.FormatInt(grants.Omitted, 10) + " more are not shown."))
	}
	return out.String()
}

// appFolderPickerTitle is the picker's title: the app and the access the
// folder gets.
func appFolderPickerTitle(title, name string, read bool) string {
	if strings.TrimSpace(title) == "" {
		title = name
	}
	access := "read and change"
	if read {
		access = "read and run"
	}
	return "Choose a folder for " + title + " (" + access + ")"
}

// appFolderName is a folder's own name, the drive or share for a root.
func appFolderName(folder string) string {
	clean := strings.TrimRight(strings.ReplaceAll(folder, "/", `\`), `\`)
	if i := strings.LastIndex(clean, `\`); i >= 0 && i+1 < len(clean) {
		return clean[i+1:]
	}
	if base := filepath.Base(folder); base != "." && base != `\` && base != "/" {
		return strings.TrimSuffix(base, ":")
	}
	return "Folder"
}

// appSectionsPlaceholder is where name's declared sections go on its page.
// The app's own helper answers them, so the page arrives without them and
// its script puts them there (appSectionsArrive). A helper that is busy or
// does not answer never holds the page.
func appSectionsPlaceholder(name string) string {
	return `<div hidden data-oa-sections-place data-oa-app="` + html.EscapeString(name) + `"></div>`
}

// appSectionsView is GET /app/<name>/sections: every section place shows,
// or the one named section, as {"html"}. Setup's card and a section that
// rereads itself use it.
func (p *servicePanel) appSectionsView(w http.ResponseWriter, r *http.Request, key, name string) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	place := appSectionsPlace(r.URL.Query().Get("place"))
	if place != appSectionsInSetup {
		place = appSectionsOnPage
	}
	ctx, cancel := context.WithTimeout(r.Context(), appSectionReadBudget)
	defer cancel()
	s, err := appSectionsRead(ctx, name)
	if err != nil {
		panelError(w, err)
		return
	}
	out := ""
	if s != nil {
		s.key, s.enrollment = key, p.appEnrollmentReader(ctx, name)
		if id := r.URL.Query().Get("section"); id != "" {
			if sec := s.section(id); sec != nil && (place == appSectionsOnPage || sec.Setup) {
				out = s.render(sec, place)
			}
		} else {
			out = s.renderAll(place)
		}
	}
	panelJSON(w, map[string]string{"html": out})
}

// appFollowReply is one follow step of a status block.
type appFollowReply struct {
	// Outcome is unchanged, changed (Rows and the new position), gone (the
	// page reads the whole section again) or busy (the Panel serves enough
	// follows; the block rereads with its section).
	Outcome  string `json:"outcome"`
	Revision string `json:"revision,omitempty"`
	Epoch    string `json:"epoch,omitempty"`
	Rows     string `json:"rows,omitempty"`
}

// appSectionFollow is GET /app/<name>/section-follow: it waits through
// app_changes for a change after the block's revision and answers the
// block's rows again when one arrives.
func (p *servicePanel) appSectionFollow(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), appSectionFollowWait+appSectionFollowSlack+appSectionFollowEvery)
	defer cancel()
	done, entered := appFollowEnter(ctx, name+"\x00"+q.Get("section")+"\x00"+q.Get("instance"))
	if !entered {
		panelJSON(w, appFollowReply{Outcome: "busy"})
		return
	}
	defer done()
	s := appSectionsOpen(ctx, name)
	var sec *registrationwire.PanelSection
	if s != nil {
		sec = s.section(q.Get("section"))
	}
	if sec == nil || sec.Kind != registrationwire.PanelSectionKindStatus || sec.Context == "" {
		panelJSON(w, appFollowReply{Outcome: "gone"})
		return
	}
	if err := s.live(); err != nil {
		panelError(w, err)
		return
	}
	instance := q.Get("instance")
	if !slices.Contains(s.instances, instance) {
		panelJSON(w, appFollowReply{Outcome: "gone"})
		return
	}
	ref := appmodel.ContextRef{Instance: instance, Context: sec.Context, Epoch: q.Get("epoch")}
	request := appmodel.ChangesRequest{Context: ref, AfterRevision: q.Get("revision"), WaitMs: appSectionFollowWait.Milliseconds()}
	result, err := s.read(instance, "app_changes", string(appmodel.EncodeChangesRequestAt(&request, 0)))
	if err != nil {
		panelError(w, err)
		return
	}
	if result.Outcome != applications.OutcomeApplied || result.Answer == nil || result.Answer.Changes == nil {
		slog.Warn("{app}'s context {context} cannot be followed: {outcome} {reason}", "component", "app page", "app", name, "context", sec.Context, "outcome", result.Outcome, "reason", result.Reason)
		panelJSON(w, appFollowReply{Outcome: "gone"})
		return
	}
	batch := result.Answer.Changes
	switch {
	case batch.Outcome == appmodel.ReadingOutcomePage && len(batch.Changes) == 0:
		panelJSON(w, appFollowReply{Outcome: "unchanged", Revision: batch.Revision, Epoch: ref.Epoch})
		return
	case batch.Outcome == appmodel.ReadingOutcomePage || batch.Outcome == appmodel.ReadingOutcomeGap:
	default:
		panelJSON(w, appFollowReply{Outcome: "gone"})
		return
	}
	snapshot, err := s.snapshot(ref)
	if err != nil {
		slog.Warn("{app}'s context {context} is unreadable: {cause}", "component", "app page", "app", name, "context", sec.Context, "cause", err)
		panelJSON(w, appFollowReply{Outcome: "gone"})
		return
	}
	panelJSON(w, appFollowReply{Outcome: "changed", Revision: snapshot.Revision, Epoch: ref.Epoch, Rows: appStatusRows(snapshot)})
}

// appSectionBody is a section action's request.
type appSectionBody struct {
	Confirm   bool            `json:"confirm"`
	Section   string          `json:"section"`
	Instance  string          `json:"instance,omitempty"`
	Command   string          `json:"command,omitempty"`
	Entity    string          `json:"entity,omitempty"`
	Revision  string          `json:"revision,omitempty"`
	Context   string          `json:"context,omitempty"`
	Epoch     string          `json:"epoch,omitempty"`
	Key       string          `json:"key,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	Workspace string          `json:"workspace,omitempty"`
	Read      *bool           `json:"read,omitempty"`
}

// appSectionReply is a section action's answer: one sentence, and the
// value or the section as they now read.
type appSectionReply struct {
	Outcome string `json:"outcome"`
	Message string `json:"message"`
	Value   any    `json:"value,omitempty"`
	Locked  bool   `json:"locked,omitempty"`
	HTML    string `json:"html,omitempty"`
}

func decodeAppSection(w http.ResponseWriter, r *http.Request) (appSectionBody, bool) {
	var body appSectionBody
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return body, false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || !body.Confirm || body.Section == "" {
		http.Error(w, "one confirmed section request is required", http.StatusBadRequest)
		return body, false
	}
	return body, true
}

// appSectionOf is the declared section of kind the request names.
func appSectionOf(ctx context.Context, w http.ResponseWriter, name, id string, kind registrationwire.PanelSectionKind) (*appSectionReads, *registrationwire.PanelSection, bool) {
	s := appSectionsOpen(ctx, name)
	if s == nil {
		panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "This section is unavailable right now; nothing was changed."})
		return nil, nil, false
	}
	sec := s.section(id)
	if sec == nil || sec.Kind != kind {
		http.Error(w, "this app declares no such section", http.StatusBadRequest)
		return nil, nil, false
	}
	return s, sec, true
}

// appSectionPressed reads the section, the instance and the button a press
// names. ok is false when it has already answered.
func appSectionPressed(ctx context.Context, w http.ResponseWriter, name string, body appSectionBody) (*appSectionReads, *registrationwire.PanelSection, appSectionButton, bool) {
	s, sec, ok := appSectionOf(ctx, w, name, body.Section, registrationwire.PanelSectionKindCommands)
	if !ok {
		return nil, nil, appSectionButton{}, false
	}
	unavailable := appSectionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was run."}
	if err := s.live(); err != nil {
		slog.Warn("the instances of {app} are unreadable: {cause}", "component", "app page", "app", name, "cause", err)
		panelJSON(w, unavailable)
		return nil, nil, appSectionButton{}, false
	}
	if !slices.Contains(s.instances, body.Instance) {
		panelJSON(w, appSectionReply{Outcome: "stale", Message: "It is no longer running; nothing was run."})
		return nil, nil, appSectionButton{}, false
	}
	buttons, err := s.buttons(sec, body.Instance)
	if err != nil {
		slog.Warn("{app}'s commands are unreadable: {cause}", "component", "app page", "app", name, "cause", err)
		panelJSON(w, unavailable)
		return nil, nil, appSectionButton{}, false
	}
	i := slices.IndexFunc(buttons, func(c appSectionButton) bool { return c.Name == body.Command })
	if i < 0 {
		panelJSON(w, appSectionReply{Outcome: "stale", Message: "It no longer offers this; nothing was run."})
		return nil, nil, appSectionButton{}, false
	}
	return s, sec, buttons[i], true
}

// appPickerCommandRunes bounds the app-supplied command title in the folder
// picker's title.
const appPickerCommandRunes = 60

// appInputPickerTitle is the folder picker's title for a folder input: the
// app and the command the folder is for, the command's title cut at
// appPickerCommandRunes.
func appInputPickerTitle(title, name, command string) string {
	if strings.TrimSpace(title) == "" {
		title = name
	}
	command = strings.Join(strings.Fields(command), " ")
	if utf8.RuneCountInString(command) > appPickerCommandRunes {
		command = string([]rune(command)[:appPickerCommandRunes-1]) + "…"
	}
	return "Choose a folder for " + title + " (" + command + ")"
}

// appSectionCommand is POST /app/<name>/command: one button's press, a Call
// as the bound Panel with a fresh key. Class, rights, Asks, by_person and
// starter-only rules decide it; the Panel adds no confirmation. An entity
// input's press names the entity, which must still be one the button
// offers; a folder input's press opens the native folder picker here, and
// the call carries the person's pick.
func (p *servicePanel) appSectionCommand(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppSection(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	s, sec, command, ok := appSectionPressed(ctx, w, name, body)
	if !ok {
		return
	}
	if body.Entity != "" && (command.input == nil || command.input.Source != registrationwire.PanelInputSourceEntity) {
		http.Error(w, "this button sends no entity", http.StatusBadRequest)
		return
	}
	notAccepted := appSectionReply{Outcome: "invalid", Message: command.Title + " does not accept this; nothing was run."}
	arguments := ""
	switch {
	case command.input == nil:
		arguments, _ = appSectionArguments(command.InputSchema)
	case command.input.Source == registrationwire.PanelInputSourceEntity:
		entry, err := s.contextOf(body.Instance, sec.Context)
		var entities []appmodel.Entity
		if err == nil {
			entities, err = s.entities(entry)
		}
		if err != nil {
			slog.Warn("{app}'s context {context} is unreadable: {cause}", "component", "app page", "app", name, "context", sec.Context, "cause", err)
			panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was run."})
			return
		}
		if !slices.ContainsFunc(appSectionEntities(entities, command.Targets), func(e appmodel.Entity) bool { return e.ID == body.Entity }) {
			panelJSON(w, appSectionReply{Outcome: "stale", Message: "It no longer shows this; nothing was run."})
			return
		}
		if arguments, ok = appSectionInputArguments(command.InputSchema, command.input.Member, body.Entity); !ok {
			panelJSON(w, notAccepted)
			return
		}
	default:
		// The picker waits on the person, outside the call's budget; the
		// press is read again after the pick.
		cancel()
		p.mu.Lock()
		pick := p.directoryPicker
		p.mu.Unlock()
		if pick == nil {
			panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "The folder picker is unavailable here; nothing was run."})
			return
		}
		folder, err := pick(win.WithDirectoryTitle(r.Context(), appInputPickerTitle(s.title, name, command.Title)))
		if err != nil {
			if r.Context().Err() == nil {
				slog.Warn("the folder picker for {app} failed: {cause}", "component", "app page", "app", name, "cause", err)
				panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "The folder picker did not open; nothing was run."})
			}
			return
		}
		if folder == "" {
			panelJSON(w, appSectionReply{Outcome: "canceled"})
			return
		}
		after, cancelAfter := panelCall(r)
		defer cancelAfter()
		ctx = after
		if s, sec, command, ok = appSectionPressed(ctx, w, name, body); !ok {
			return
		}
		if command.input == nil || command.input.Source != registrationwire.PanelInputSourceFolder {
			panelJSON(w, appSectionReply{Outcome: "stale", Message: "It no longer offers this; nothing was run."})
			return
		}
		if arguments, ok = appSectionInputArguments(command.InputSchema, command.input.Member, folder); !ok {
			panelJSON(w, notAccepted)
			return
		}
	}
	p.logAction(ctx, "application.command", map[string]string{"application.name": name, "application.command": command.Name})
	revision := body.Revision
	result, err := s.call(body.Instance, command.Name, arguments, sec.Context, revision)
	if err == nil && revision != "" && appCommandMoved(result) {
		// The person decided on what the page showed. When the app shows
		// the same control again, unchanged, that decision stands at its
		// new revision, and the call is sent once more.
		again, moved := appSectionShownAgain(ctx, name, body, sec, command)
		if again == nil || moved == revision {
			panelJSON(w, appSectionReply{Outcome: "stale", Message: "It no longer shows this; nothing was run."})
			return
		}
		slog.Info("{app} moved on before {command} ran; the control is unchanged, so it runs at the new revision", "component", "app page", "app", name, "command", command.Name)
		revision = moved
		result, err = again.call(body.Instance, command.Name, arguments, sec.Context, revision)
		if err == nil && appCommandMoved(result) {
			panelJSON(w, appSectionReply{Outcome: "stale", Message: "It no longer shows this; nothing was run."})
			return
		}
	}
	if err != nil {
		slog.Warn("{app}'s {command} did not answer: {cause}", "component", "app page", "app", name, "command", command.Name, "cause", err)
		panelJSON(w, appSectionReply{Outcome: "unknown", Message: command.Title + " did not answer. Try again."})
		return
	}
	panelJSON(w, appCommandReply(command.Title, result))
}

// shownContext is the context whose revision a commands block shows: entry
// for a section that names its context, and for one that names none the
// first context the instance publishes, which a call without a context
// runs in. It is nil when the instance publishes none or its contexts
// cannot be read.
func (s *appSectionReads) shownContext(sec *registrationwire.PanelSection, instance string, entry *appmodel.ContextEntry) *appmodel.ContextEntry {
	if sec.Context != "" {
		return entry
	}
	page, ok := s.contexts[instance]
	if !ok {
		if _, err := s.contextOf(instance, ""); err != nil {
			return nil
		}
		page = s.contexts[instance]
	}
	if page == nil || len(page.Contexts) == 0 {
		return nil
	}
	return &page.Contexts[0]
}

// appSectionShownAgain reads the app again after a press met a revision the
// app had moved on from. It returns the fresh reads and the revision the
// section's context now shows when the same control is there: the same
// command with the same title, description, class, schemas, targets and
// input, and for an entity input the same entity still offered. It returns
// nil otherwise, and when the page drew no context or the context shown
// now is another one or has a new epoch.
func appSectionShownAgain(ctx context.Context, name string, body appSectionBody, sec *registrationwire.PanelSection, pressed appSectionButton) (*appSectionReads, string) {
	s := appSectionsOpen(ctx, name)
	if s == nil {
		return nil, ""
	}
	again := s.section(body.Section)
	if again == nil || again.Kind != registrationwire.PanelSectionKindCommands || again.Context != sec.Context {
		return nil, ""
	}
	if s.live() != nil || !slices.Contains(s.instances, body.Instance) {
		return nil, ""
	}
	buttons, err := s.buttons(again, body.Instance)
	if err != nil {
		return nil, ""
	}
	i := slices.IndexFunc(buttons, func(c appSectionButton) bool { return c.Name == pressed.Name })
	if i < 0 || !sameAppSectionButton(buttons[i], pressed) {
		return nil, ""
	}
	var entry *appmodel.ContextEntry
	if again.Context != "" {
		if entry, err = s.contextOf(body.Instance, again.Context); err != nil || entry == nil {
			return nil, ""
		}
	}
	shown := s.shownContext(again, body.Instance, entry)
	if shown == nil || shown.Revision == "" || body.Epoch == "" ||
		shown.Context.Context != body.Context || shown.Context.Epoch != body.Epoch {
		return nil, ""
	}
	if body.Entity != "" {
		entities, err := s.entities(entry)
		if err != nil || !slices.ContainsFunc(appSectionEntities(entities, buttons[i].Targets), func(e appmodel.Entity) bool { return e.ID == body.Entity }) {
			return nil, ""
		}
	}
	return s, shown.Revision
}

// sameAppSectionButton reports two reads of one control that show and send
// the same: title, description, class, schemas, targets and input.
func sameAppSectionButton(a, b appSectionButton) bool {
	if a.Name != b.Name || a.Title != b.Title || a.Description != b.Description || a.Class != b.Class ||
		string(a.InputSchema) != string(b.InputSchema) || string(a.OutputSchema) != string(b.OutputSchema) || !slices.Equal(a.Targets, b.Targets) {
		return false
	}
	if (a.input == nil) != (b.input == nil) {
		return false
	}
	return a.input == nil || *a.input == *b.input
}

// appCommandMoved reports an answer that applied nothing because the app
// moved on from the revision the page showed.
func appCommandMoved(result applications.CallResult) bool {
	if result.Outcome != applications.OutcomeApplied || result.Answer == nil || result.Answer.Result == nil {
		return false
	}
	switch result.Answer.Result.Outcome {
	case appmodel.CommandOutcomeStale, appmodel.CommandOutcomeConflict:
		return true
	}
	return false
}

// appCommandReply is a command call's outcome in one sentence; a refusal
// gives its reason as Stop does.
func appCommandReply(title string, result applications.CallResult) appSectionReply {
	switch result.Outcome {
	case applications.OutcomeApplied:
	case applications.OutcomeUnknown, applications.OutcomeUnavailable:
		return appSectionReply{Outcome: result.Outcome.String(), Message: title + " did not answer. Try again."}
	default:
		return appSectionReply{Outcome: "refused", Message: title + " did not run: " + appCommandReason(result.Outcome.String(), result.Reason) + "."}
	}
	if result.Answer == nil || result.Answer.Result == nil {
		return appSectionReply{Outcome: "unknown", Message: title + " did not answer. Try again."}
	}
	switch answer := result.Answer.Result; answer.Outcome {
	case appmodel.CommandOutcomeApplied:
		return appSectionReply{Outcome: "applied", Message: title + " is done."}
	case appmodel.CommandOutcomeAccepted:
		return appSectionReply{Outcome: "applied", Message: title + " started."}
	case appmodel.CommandOutcomeUnknown, appmodel.CommandOutcomeUnavailable, appmodel.CommandOutcomeFailed:
		return appSectionReply{Outcome: answer.Outcome.String(), Message: title + " did not finish. Try again."}
	default:
		return appSectionReply{Outcome: "refused", Message: title + " did not run: " + appCommandReason(answer.Outcome.String(), answer.Reason) + "."}
	}
}

// appCommandReason is a refusal in plain words, as appStopReason: the
// application's own sentence, else the outcome in words.
func appCommandReason(outcome, reason string) string {
	switch {
	case strings.Contains(reason, " "):
		return strings.TrimSuffix(reason, ".")
	case outcome == "not_permitted" || outcome == "forbidden":
		return "OpenAbstractions did not allow the Panel to run it"
	}
	return "it answered " + strings.ReplaceAll(outcome, "_", " ")
}

// appSectionSetting is POST /app/<name>/setting: one declared key's change,
// written with ReplaceUser at the user revision and read back.
func (p *servicePanel) appSectionSetting(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppSection(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	s, sec, ok := appSectionOf(ctx, w, name, body.Section, registrationwire.PanelSectionKindSettings)
	if !ok {
		return
	}
	d := s.setting(body.Key)
	if d == nil || !slices.Contains(sec.Keys, body.Key) {
		http.Error(w, "this section shows no such setting", http.StatusBadRequest)
		return
	}
	value, ok := appSettingValue(d, body.Value)
	if !ok {
		panelJSON(w, p.appSettingAnswer(ctx, name, d, "invalid", "This value is not allowed; nothing was changed."))
		return
	}
	outcome, message := appSettingWrite(ctx, d.Key, value)
	if outcome == "applied" {
		p.logAction(ctx, "application.setting", map[string]string{"application.name": name, "setting.key": d.Key})
	}
	panelJSON(w, p.appSettingAnswer(ctx, name, d, outcome, message))
}

// appSettingAnswer adds the key's value as config now reads it.
func (p *servicePanel) appSettingAnswer(ctx context.Context, name string, d *registrationwire.SettingDeclaration, outcome, message string) appSectionReply {
	reply := appSectionReply{Outcome: outcome, Message: message}
	reads, err := appSettingsRead(ctx, name, []*registrationwire.SettingDeclaration{d})
	if err != nil {
		slog.Warn("{app}'s setting {setting} is unreadable: {cause}", "component", "app page", "app", name, "setting", d.Key, "cause", err)
		return reply
	}
	read := reads[d.Key]
	reply.Value, reply.Locked = appSettingJSON(read.value), read.locked
	return reply
}

// appSettingWrite replaces one user value. One conflict is another save
// landing between the read and the write; the second reading decides.
func appSettingWrite(ctx context.Context, key string, value wire.Value) (string, string) {
	unavailable := "Settings are unavailable right now; nothing was changed."
	transport, err := appSettingsTransport(ctx, (&wire.ConfigEditorV2Dispatcher{}).ServiceContract())
	if err != nil {
		slog.Warn("the setting {setting} was not saved: {cause}", "component", "app page", "setting", key, "cause", err)
		return "unavailable", unavailable
	}
	editor := wire.NewConfigEditorV2Client(transport)
	for range 2 {
		user, err := editor.ReadUser()
		if err != nil || user.Outcome != wire.ReadOutcomeRead || user.Snapshot == nil {
			slog.Warn("the setting {setting} was not saved: your settings read {outcome}{cause}", "component", "app page", "setting", key, "outcome", user.Outcome, "cause", appBoxErr(err))
			return "unavailable", unavailable
		}
		result, err := editor.ReplaceUser(user.Snapshot.Revision, []wire.Change{{Key: key, Set: &value}})
		if err != nil {
			slog.Warn("the setting {setting} was not saved: {cause}", "component", "app page", "setting", key, "cause", err)
			return "unavailable", unavailable
		}
		switch result.Outcome {
		case wire.ReplaceOutcomeApplied:
			return "applied", "Saved."
		case wire.ReplaceOutcomeConflict:
			continue
		case wire.ReplaceOutcomeNotPermitted:
			return "not_permitted", "Your administrator set this; nothing was changed."
		case wire.ReplaceOutcomeInvalid:
			return "invalid", "This value is not allowed; nothing was changed."
		case wire.ReplaceOutcomeForbidden:
			return "forbidden", "OpenAbstractions did not let this Panel change it; nothing was changed."
		}
		slog.Warn("the setting {setting} was not saved: {outcome}", "component", "app page", "setting", key, "outcome", result.Outcome)
		return result.Outcome.String(), unavailable
	}
	return "conflict", "Your settings changed meanwhile; nothing was changed. Try again."
}

// appSectionFolder is POST /app/<name>/folder: Add folder…. The Panel opens
// the native folder picker itself; the page names the workspace and the
// access, and the folder is the person's pick. Cancel changes nothing.
func (p *servicePanel) appSectionFolder(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppSection(w, r)
	if !ok {
		return
	}
	app := appBoxName(name)
	if app == "" || body.Workspace == "" || len(body.Workspace) > appWorkspaceBytes || body.Read == nil {
		http.Error(w, "this app has no such box", http.StatusBadRequest)
		return
	}
	read, cancelRead := panelCall(r)
	s, sec, ok := appSectionOf(read, w, name, body.Section, registrationwire.PanelSectionKindFolders)
	if ok {
		// The picker's title names the app by its kept title.
		if err := s.live(); err != nil {
			slog.Warn("{app}'s title is unreadable for the folder picker: {cause}", "component", "app page", "app", name, "cause", err)
		}
	}
	cancelRead()
	if !ok {
		return
	}
	p.mu.Lock()
	pick := p.directoryPicker
	p.mu.Unlock()
	if pick == nil {
		panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "The folder picker is unavailable here; nothing was changed."})
		return
	}
	folder, err := pick(win.WithDirectoryTitle(r.Context(), appFolderPickerTitle(s.title, name, *body.Read)))
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("the folder picker for {app} failed: {cause}", "component", "app page", "app", name, "cause", err)
			panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "The folder picker did not open; nothing was changed."})
		}
		return
	}
	if folder == "" {
		panelJSON(w, appSectionReply{Outcome: "canceled"})
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	door, err := appPanelDoor(ctx)
	if err != nil {
		panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was changed."})
		return
	}
	grants, err := door.GrantBoxFolder(app, body.Workspace, folder, *body.Read)
	switch {
	case appUnknownMethod(err):
		slog.Warn("the runtime grants no box folders (GrantBoxFolder answered unknown_method)", "component", "app page")
		panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "This OpenAbstractions cannot give it folders; nothing was changed."})
		return
	case err != nil:
		slog.Warn("{app}'s folder grant did not answer: {cause}", "component", "app page", "app", name, "cause", err)
		panelJSON(w, appSectionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was changed."})
		return
	}
	id := s.groupID(sec, appSectionsPlace(r.URL.Query().Get("place")))
	switch grants.Outcome {
	case applications.OutcomeApplied:
		p.logAction(ctx, "application.box.grant", map[string]string{"application.name": name, "box.workspace": body.Workspace})
		panelJSON(w, appSectionReply{Outcome: "applied", Message: appFolderName(folder) + " was added.", HTML: appFoldersBody(&grants, id)})
	case applications.OutcomeForbidden:
		panelJSON(w, appSectionReply{Outcome: "forbidden", Message: "OpenAbstractions did not let this Panel give it the folder; nothing was changed."})
	default:
		slog.Info("{app}'s folder grant answered {outcome} {reason}", "component", "app page", "app", name, "outcome", grants.Outcome, "reason", grants.Reason)
		panelJSON(w, appSectionReply{Outcome: grants.Outcome.String(), Message: "The folder was not added; nothing was changed."})
	}
}

// appSectionsScript drives declared sections on the app page and in
// Setup's cards: command buttons (with an input's entity id; a folder
// input's picker opens in the Panel), setting controls and Add folder… post
// to their own routes, status blocks follow their context's changes, and a
// section with nothing live to follow reads itself again every ten seconds
// while the page is visible. Every app-supplied word arrives escaped from
// the server.
const appSectionsScript = `
const appSectionPath=(app,action)=>'/app/'+encodeURIComponent(app)+'/'+action;
function appSectionGroup(node){return node&&node.closest?node.closest('[data-oa-section]'):null}
function appSectionPause(ms){return new Promise(resolve=>setTimeout(resolve,ms))}
function appSectionNode(markup){const t=document.createElement('template');t.innerHTML=markup;return t.content.firstElementChild}
async function appSectionReread(group){
 const r=await call(appSectionPath(group.dataset.oaApp,'sections')+'?'+new URLSearchParams({place:group.dataset.oaPlace,section:group.dataset.oaSection}));
 if(!group.isConnected)return;
 const next=r&&r.html?appSectionNode(r.html):null;
 if(!next){group.hidden=true;return}
 group.replaceWith(next);appSectionsStart(next)}
// Every block the page shows follows its instance; each block's next follow
// starts at least a second after its last. A follow the Panel answers busy
// has waited its whole time for a place and follows again.
async function appSectionFollow(block){
 const group=appSectionGroup(block);
 while(block.isConnected){
  const started=Date.now();let r=null;
  try{r=await call(appSectionPath(group.dataset.oaApp,'section-follow')+'?'+new URLSearchParams({section:group.dataset.oaSection,instance:block.dataset.oaInstance,epoch:block.dataset.oaEpoch,revision:block.dataset.oaRevision}))}catch(e){}
  if(!block.isConnected)return;
  if(!r){await appSectionPause(5000);continue}
  if(r.outcome==='unchanged')block.dataset.oaRevision=r.revision||block.dataset.oaRevision;
  else if(r.outcome==='changed'){const rows=block.querySelector('[data-oa-rows]');if(rows)rows.innerHTML=r.rows||'';block.dataset.oaRevision=r.revision||'';block.dataset.oaEpoch=r.epoch||''}
  else if(r.outcome==='busy')continue
  else{await appSectionPause(2000);if(block.isConnected)try{await appSectionReread(group)}catch(e){}return}
  await appSectionPause(Math.max(0,1000-(Date.now()-started)))}}
async function appSectionRefresh(group){
 if(group.oaRefreshing)return;group.oaRefreshing=true;
 while(group.isConnected){await appSectionPause(10000);if(!group.isConnected)return;if(document.visibilityState==='hidden')continue;try{await appSectionReread(group)}catch(e){}return}}
function appSectionsStart(root){
 if(!root||!root.querySelectorAll)return;
 const groups=root.matches&&root.matches('[data-oa-section]')?[root]:[...root.querySelectorAll('[data-oa-section]')];
 for(const group of groups){let refresh=group.hasAttribute('data-oa-refresh');for(const block of group.querySelectorAll('[data-oa-follow]'))appSectionFollow(block);if(refresh)appSectionRefresh(group)}}
document.addEventListener('click',async event=>{
 const button=event.target&&event.target.closest?event.target.closest('button[data-oa-command],button[data-oa-folder-add]'):null;const group=appSectionGroup(button);if(!group)return;
 const status=button.dataset.status,app=group.dataset.oaApp,section=group.dataset.oaSection;
 if(button.hasAttribute('data-oa-command')){
  const entity=button.dataset.oaEntity,folder=button.hasAttribute('data-oa-pick-folder');
  const request={confirm:true,section,instance:button.dataset.oaInstance,command:button.dataset.oaCommand};if(entity!==undefined)request.entity=entity;
  const drawn=button.closest('[data-oa-block]');let revision=drawn&&drawn.dataset.oaRevision;
  if(drawn&&drawn.dataset.oaContext!==undefined)for(const shown of group.querySelectorAll('[data-oa-follow]'))if(shown.dataset.oaInstance===button.dataset.oaInstance&&shown.dataset.oaContext===drawn.dataset.oaContext&&shown.dataset.oaEpoch===drawn.dataset.oaEpoch&&shown.dataset.oaRevision)revision=shown.dataset.oaRevision;
  if(revision)request.revision=revision;if(drawn&&drawn.dataset.oaContext!==undefined){request.context=drawn.dataset.oaContext;request.epoch=drawn.dataset.oaEpoch}
  button.disabled=true;oaSetStatus(status,'loading',folder?'Choosing a folder…':entity!==undefined?'Running…':'Running '+button.textContent+'…');
  try{const r=await call(appSectionPath(app,'command'),request);oaSetStatus(status,r.outcome==='applied'?'ok':r.outcome==='canceled'?'idle':'error',r.message||'')}catch(e){oaShowError(status,e)}
  button.disabled=false;return}
 const row=button.closest('.oa-row'),access=row&&row.querySelector('[data-oa-folder-access]');
 button.disabled=true;oaSetStatus(status,'loading','Choosing a folder…');
 try{const r=await call(appSectionPath(app,'folder')+'?'+new URLSearchParams({place:group.dataset.oaPlace}),{confirm:true,section,workspace:button.dataset.oaWorkspace,read:!access||access.value!=='change'});
  if(r.outcome==='applied'&&r.html){const h2=group.querySelector('h2');group.replaceChildren(...(h2?[h2]:[]));group.insertAdjacentHTML('beforeend',r.html)}
  else button.disabled=false;
  oaSetStatus(status,r.outcome==='applied'?'ok':r.outcome==='canceled'?'idle':'error',r.message||'')}catch(e){button.disabled=false;oaShowError(status,e)}});
document.addEventListener('change',async event=>{
 const control=event.target&&event.target.closest?event.target.closest('[data-oa-setting]'):null;const group=appSectionGroup(control);if(!group)return;
 const status=control.dataset.status,value=control.type==='checkbox'?!!control.checked:control.type==='number'?Number(control.value):control.value;
 control.disabled=true;oaSetStatus(status,'loading','Saving…');
 try{const r=await call(appSectionPath(group.dataset.oaApp,'setting'),{confirm:true,section:group.dataset.oaSection,key:control.dataset.oaSetting,value});
  if(r.value!==undefined){if(control.type==='checkbox')control.checked=!!r.value;else control.value=String(r.value)}
  control.disabled=!!r.locked;oaSetStatus(status,r.outcome==='applied'?'ok':'error',r.message)}catch(e){control.disabled=false;oaShowError(status,e)}});
appSectionsStart(document);
// appSectionsArrive puts the app's sections in the page's place for them.
// They come from the app's own helper, so the page opens without them; a
// read that fails is made again while the page is open.
async function appSectionsArrive(place){
 for(let wait=2000;place&&place.isConnected;wait=Math.min(wait*2,30000)){
  let r=null;try{r=await call(appSectionPath(place.dataset.oaApp,'sections'))}catch(e){}
  if(!place.isConnected)return;
  if(r){const t=document.createElement('template');t.innerHTML=r.html||'';const arrived=[...t.content.children];place.replaceWith(t.content);for(const group of arrived)appSectionsStart(group);return}
  await appSectionPause(wait)}}
appSectionsArrive(document.querySelector('[data-oa-sections-place]'));
// setupAppSections puts each integration's setup sections in its Catalog
// card, once per card.
function setupAppSections(){
 if(typeof setupIntegrations!=='function'||typeof setupRowNodes==='undefined')return;
 for(const g of setupIntegrations()){const row=setupRowNodes.get(g.id);if(!row||!row.details)continue;
  const read=row.details.oaSectionsRead||(row.details.oaSectionsRead=new Set());
  for(const name of g.registrations||[]){if(read.has(name))continue;read.add(name);
   call(appSectionPath(name,'sections')+'?place=setup').then(r=>{if(!r||!r.html)return;const box=document.createElement('div');box.setAttribute('data-oa-app-sections','');box.innerHTML=r.html;row.details.append(box);appSectionsStart(box)}).catch(()=>{})}}}
`
