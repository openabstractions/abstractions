package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/monitor/win"
)

// The fakes below stand behind the real generated dispatchers and clients,
// so every record crosses the generated codecs as it does from the runtime.

const sectionsApp = "example"

// appPageArrived is the example app's page as it stands once its script has
// put the app's sections in their place.
func appPageArrived(t *testing.T, p *servicePanel) string {
	t.Helper()
	rec := appPageGet(t, p, "/app/"+sectionsApp+"?k="+appPageKey+"&platform=windows")
	doc, place := rec.Body.String(), appSectionsPlaceholder(sectionsApp)
	if rec.Code != 200 || strings.Count(doc, place) != 1 {
		t.Fatalf("the page answered %d with %d places for the sections", rec.Code, strings.Count(doc, place))
	}
	var arrived map[string]string
	if err := json.Unmarshal(appPageRead(t, p, "/app/"+sectionsApp+"/sections").Body.Bytes(), &arrived); err != nil {
		t.Fatal(err)
	}
	return strings.Replace(doc, place, arrived["html"], 1)
}

// sectionsManifest declares one section of each kind the Panel renders, a
// pane, and a kind this Panel does not know. The setup-marked settings
// section also shows in Setup's card.
func sectionsManifest(t *testing.T) *registrationwire.PanelManifest {
	t.Helper()
	declared := registrationwire.PanelManifest{Name: sectionsApp,
		Settings: []registrationwire.SettingDeclaration{{Key: sectionsApp + ".mode", Kind: registrationwire.SettingKindChoice, Description: "Mode <i>",
			Choices: []string{"fast", "careful"}, DefaultText: "fast"}},
		Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
			{ID: "state", Title: "Queue <b>", Kind: registrationwire.PanelSectionKindStatus, Context: "main"},
			{ID: "actions", Title: "Actions", Kind: registrationwire.PanelSectionKindCommands, Context: "main"},
			{ID: "prefs", Title: "Preferences", Kind: registrationwire.PanelSectionKindSettings, Keys: []string{sectionsApp + ".mode"}, Setup: true},
			{ID: "files", Title: "Folders", Kind: registrationwire.PanelSectionKindFolders},
			{ID: "extra", Title: "Extra", Kind: registrationwire.PanelSectionKindPane, Pane: &registrationwire.PanelPane{Bundle: "pane/index.html", SHA256: strings.Repeat("ab", 32), API: "pane-host@1"}},
			{ID: "future", Title: "Future", Kind: registrationwire.PanelSectionKind("chart")},
		}}}
	decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

// sectionsOperator is the runtime's person door, operator@1.
type sectionsOperator struct {
	applications.ApplicationsOperator
	mu       sync.Mutex
	manifest *registrationwire.PanelManifest
	old      bool // an older runtime: ReadPanel and ReadBoxGrants answer unknown_method
	grants   []applications.BoxGrant
	granted  []string
	hold     chan struct{} // the app's sections answer once it is closed
	unread   bool          // the declaration cannot be read now
}

func (f *sectionsOperator) ReadPanel(app string) (applications.PanelReading, error) {
	if f.hold != nil {
		<-f.hold
	}
	if f.old {
		return applications.PanelReading{}, applications.DispatchError("unknown_method")
	}
	if f.unread {
		return applications.PanelReading{Outcome: applications.OutcomeUnavailable, Application: app}, nil
	}
	if f.manifest == nil || app != f.manifest.Name {
		return applications.PanelReading{Outcome: applications.OutcomeUnknown, Application: app, Reason: "unknown"}, nil
	}
	return applications.PanelReading{Outcome: applications.OutcomePage, Application: app, Manifest: f.manifest, Digest: "sha256:" + strings.Repeat("0", 64), Reason: "page"}, nil
}

func (f *sectionsOperator) boxGrants(outcome applications.Outcome) applications.BoxGrants {
	return applications.BoxGrants{Outcome: outcome, Application: sectionsApp, Reason: outcome.String(),
		Workspaces: []applications.BoxWorkspace{{Workspace: "main", Grants: append([]applications.BoxGrant{}, f.grants...)}}}
}

func (f *sectionsOperator) ReadBoxGrants(app string) (applications.BoxGrants, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.old {
		return applications.BoxGrants{}, applications.DispatchError("unknown_method")
	}
	return f.boxGrants(applications.OutcomePage), nil
}

func (f *sectionsOperator) GrantBoxFolder(app, workspace, folder string, read bool) (applications.BoxGrants, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = append(f.granted, app+"|"+workspace+"|"+folder+"|"+appBoxWord(read))
	f.grants = append(f.grants, applications.BoxGrant{Folder: folder, Read: read, Picked: true})
	return f.boxGrants(applications.OutcomeApplied), nil
}

// sectionsGateway is applications@3 as the bound Panel sees it: two live
// instances that publish the context main.
type sectionsGateway struct {
	applications.Applications
	mu     sync.Mutex
	refuse bool
	quiet  bool // app_changes answers at once with no change, ignoring wait_ms
	reads  int  // binding-tool calls
	calls  []appmodel.GatewayCall
	keys   []string
	value  string
	// more are commands listed and declared after sectionsCommands, and
	// entities are published in main after its queue.
	more     []appmodel.CommandSpec
	entities []appmodel.Entity
	// context names the one published context; empty is main.
	context string
	// off refuses the page's reads as a person's Never allow does. asking
	// counts binding-tool calls without require_read_permit; followed is a
	// received app_changes.
	off      bool
	asking   int
	followed bool
	// moved, when set, changes the app as it answers a press at a revision
	// it moved on from.
	moved func(g *sectionsGateway)
}

func (g *sectionsGateway) commands() []appmodel.CommandSpec {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append(slices.Clone(sectionsCommands), g.more...)
}

// The instance's commands: one the Panel can fill, one with a choice it
// cannot make, one that only proposes, and the starter-only stop.
var sectionsCommands = []appmodel.CommandSpec{
	{Name: "job.refresh", Title: "Refresh <now>", Class: appmodel.CommandClassEdit, OutputSchema: `{"type":"object"}`, Targets: []string{},
		InputSchema: `{"type":"object","properties":{"mode":{"type":"string","enum":["quick"]}},"required":["mode"],"additionalProperties":false}`},
	{Name: "job.pick", Title: "Pick", Class: appmodel.CommandClassEdit, OutputSchema: `{"type":"object"}`, Targets: []string{},
		InputSchema: `{"type":"object","properties":{"mode":{"type":"string","enum":["a","b"]}},"required":["mode"],"additionalProperties":false}`},
	{Name: "job.suggest", Title: "Suggest", Class: appmodel.CommandClassPropose, OutputSchema: `{"type":"object"}`, Targets: []string{},
		InputSchema: `{"type":"object","properties":{},"additionalProperties":false}`},
	{Name: "job.stop", Title: "Stop", Class: appmodel.CommandClassCommit, OutputSchema: `{"type":"object"}`, Targets: []string{},
		InputSchema: `{"type":"object","properties":{},"additionalProperties":false}`},
}

func (g *sectionsGateway) Observe(q applications.Query) (applications.Page, error) {
	var declared []appmodel.DeclaredCommand
	for _, c := range g.commands() {
		declared = append(declared, appmodel.DeclaredCommand{Name: c.Name, Class: c.Class})
	}
	manifest := registrationwire.Manifest{Version: "applications@3", Name: sectionsApp, Title: "Example",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: declared},
		Requests: []registrationwire.RequestedPermission{{Action: "abstraction.facade/command.commit",
			Resource: `{"command":"job.stop","caller":"starter"}`, Purpose: "Only the program that started it may stop it."}}}
	if q.Application != sectionsApp {
		return applications.Page{Outcome: applications.OutcomePage}, nil
	}
	row := nativeRegistrationFixture(manifest, `C:\Apps\Example\example.exe`, "r1", strings.Repeat("a", 64), nil)
	row.Applications[0].Instances = []fwire.ApplicationInstance{{Instance: "inst-a"}, {Instance: "inst-b"}}
	return applications.Page{Outcome: applications.OutcomePage, Registrations: []registrationwire.Registration{row}}, nil
}

func (g *sectionsGateway) Commands(q appmodel.CommandsQuery) (applications.CommandsResult, error) {
	return applications.CommandsResult{Outcome: applications.OutcomePage, Answer: &appmodel.CommandListing{Outcome: appmodel.ReadingOutcomePage,
		Application: q.Application, Instance: q.Instance, Commands: g.commands()}}, nil
}

func (g *sectionsGateway) Call(key string, call appmodel.GatewayCall) (applications.CallResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := appmodel.ContextRef{Instance: call.Instance, Context: "main", Epoch: "e1"}
	if g.context != "" {
		ref.Context = g.context
	}
	applied := func(e appmodel.Envelope) (applications.CallResult, error) {
		return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &e}, nil
	}
	value := g.value
	if value == "" {
		value = "3 waiting"
	}
	snapshot := &appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r1",
		Entities: append([]appmodel.Entity{{ID: "queue", Kind: "job", Label: "Waiting <jobs>", Properties: `{"value":"` + value + `","count":3}`}}, g.entities...)}
	if strings.HasPrefix(call.Tool, "app_") {
		g.reads++
		if call.RequireReadPermit == nil || !*call.RequireReadPermit {
			g.asking++
		}
		g.followed = g.followed || call.Tool == "app_changes"
	}
	if g.off && call.Tool == "app_contexts" {
		return applied(appmodel.Envelope{Contexts: &appmodel.ContextPage{Outcome: appmodel.ReadingOutcomeNotPermitted, Reason: "rights:not_granted"}})
	}
	switch call.Tool {
	case "app_contexts":
		return applied(appmodel.Envelope{Contexts: &appmodel.ContextPage{Outcome: appmodel.ReadingOutcomePage,
			Contexts: []appmodel.ContextEntry{{Context: ref, Title: "Main", Revision: "r1"}}}})
	case "app_read":
		if g.value != "" {
			snapshot.Revision = "r2"
		}
		return applied(appmodel.Envelope{Snapshot: snapshot})
	case "app_changes":
		if g.quiet {
			return applied(appmodel.Envelope{Changes: &appmodel.ChangeBatch{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r1"}})
		}
		g.value = "1 waiting"
		return applied(appmodel.Envelope{Changes: &appmodel.ChangeBatch{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r2",
			Changes: []appmodel.Change{{BaseRevision: "r1", Revision: "r2", Patch: `[{"op":"replace","path":"/entities/queue/properties/value","value":"1 waiting"}]`}}}})
	}
	g.calls, g.keys = append(g.calls, call), append(g.keys, key)
	if g.refuse {
		return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "not_permitted"}, nil
	}
	if call.ExpectedRevision != "" && call.ExpectedRevision != "r1" {
		if g.moved != nil {
			g.moved(g)
		}
		return applied(appmodel.Envelope{Result: &appmodel.CommandResult{Outcome: appmodel.CommandOutcomeConflict, Reason: "expected_revision", Revision: "r1", IdempotencyKey: key}})
	}
	return applied(appmodel.Envelope{Result: &appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r2", Effects: `{}`, IdempotencyKey: key}})
}

// sectionsConfig is config reader@2 and editor@2 holding the person's
// values for the app's declared keys.
type sectionsConfig struct {
	wire.ConfigReaderV2
	mu       sync.Mutex
	values   map[string]wire.Value
	revision int
	replaced []string
}

func (c *sectionsConfig) Read(names []string) (wire.ReadResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := wire.ReadResult{Outcome: wire.ReadOutcomeRead, Revision: "e" + string(rune('0'+c.revision))}
	for _, name := range names {
		entry := wire.Entry{Key: name, Origin: wire.KeyOrigin{Location: wire.LocationUser, State: wire.KeyStateDefault}}
		if v, ok := c.values[name]; ok {
			value := v
			entry.Value, entry.Origin.State = &value, wire.KeyStateSet
		}
		result.Entries = append(result.Entries, entry)
	}
	return result, nil
}

func (c *sectionsConfig) ReadUser() (wire.UserReadResultV2, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return wire.UserReadResultV2{Outcome: wire.ReadOutcomeRead, Snapshot: &wire.UserSnapshotV2{Revision: sectionsRevision(c.revision)}}, nil
}

func (c *sectionsConfig) ReplaceUser(revision string, changes []wire.Change) (wire.UserReplaceResultV2, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if revision != sectionsRevision(c.revision) {
		return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeConflict, Snapshot: &wire.UserSnapshotV2{Revision: sectionsRevision(c.revision)}}, nil
	}
	for _, change := range changes {
		c.replaced = append(c.replaced, revision+"|"+change.Key)
		if change.Set != nil {
			c.values[change.Key] = *change.Set
		}
	}
	c.revision++
	return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeApplied, Snapshot: &wire.UserSnapshotV2{Revision: sectionsRevision(c.revision)}}, nil
}

// sectionsLog collects this process's log lines while a test runs.
type sectionsLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *sectionsLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *sectionsLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type sectionsRig struct {
	p        *servicePanel
	operator *sectionsOperator
	gateway  *sectionsGateway
	config   *sectionsConfig
	log      *sectionsLog
}

// useSections routes the Panel's operator@1, applications@3 and config@2
// calls to the fakes, and its log to a buffer.
func useSections(t *testing.T) sectionsRig {
	t.Helper()
	_, p := appPagePanel(t, true)
	rig := sectionsRig{p: p, operator: &sectionsOperator{manifest: sectionsManifest(t)}, gateway: &sectionsGateway{},
		config: &sectionsConfig{values: map[string]wire.Value{}}, log: &sectionsLog{}}
	previousDoor, previousGateway, previousConfig := appPanelDoor, appStopTransport, appSettingsTransport
	appPanelDoor = func(context.Context) (appPanelOperator, error) {
		return applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: rig.operator}), nil
	}
	appStopTransport = func(context.Context) (applications.ApplicationsTransport, error) {
		return &applications.ApplicationsDispatcher{Handler: rig.gateway}, nil
	}
	appSettingsTransport = func(_ context.Context, contract string) (appConfigExchanger, error) {
		if contract == (&wire.ConfigEditorV2Dispatcher{}).ServiceContract() {
			return &wire.ConfigEditorV2Dispatcher{Handler: rig.config}, nil
		}
		return &wire.ConfigReaderV2Dispatcher{Handler: rig.config}, nil
	}
	previousLog := log.Writer()
	log.SetOutput(rig.log)
	t.Cleanup(func() {
		appPanelDoor, appStopTransport, appSettingsTransport = previousDoor, previousGateway, previousConfig
		log.SetOutput(previousLog)
	})
	return rig
}

func sectionsReply(t *testing.T, body []byte) appSectionReply {
	t.Helper()
	var reply appSectionReply
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatalf("reply %s: %v", body, err)
	}
	return reply
}

// A declaration with one section of each kind renders all four on the app
// page, after the Running group: two blocks of the context's rows, the
// buttons the Panel can fill, the setting with its value and the box's
// folders. A pane and an unknown kind are hidden with one log line each,
// and every app-supplied word is escaped. A status block follows its
// context's changes.
func TestAppPageRendersDeclaredSections(t *testing.T) {
	rig := useSections(t)
	rig.operator.grants = []applications.BoxGrant{{Folder: `C:\Users\person\Documents\Notes`, Read: true}}
	doc := appPageArrived(t, rig.p)
	for _, want := range []string{
		`<section id="app-section-state" class="oa-group" data-oa-section="state" data-oa-app="example" data-oa-place="page"><h2>Queue &lt;b&gt;</h2>`,
		`<span class="oa-row-label">Waiting &lt;jobs&gt;</span></div><div class="oa-row-control"><span>3 waiting</span>`,
		`id="app-section-state-1" data-oa-follow data-oa-instance="inst-`,
		`id="app-section-state-2" data-oa-follow`,
		`<h3>Instance 1 · Main</h3>`,
		`<section id="app-section-actions"`,
		`data-oa-command="job.refresh" data-oa-instance="inst-`,
		`>Refresh &lt;now&gt;</button>`,
		`<section id="app-section-prefs"`,
		`<span class="oa-row-label">Mode &lt;i&gt;</span>`,
		`<option value="fast" selected>fast</option><option value="careful">careful</option>`,
		`<section id="app-section-files"`,
		`title="C:\Users\person\Documents\Notes">Notes</span><span class="oa-row-caption">Read and run</span>`,
		`data-oa-folder-add data-oa-workspace="main"`,
		`function appSectionsStart(root){`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	for _, hidden := range []string{`app-section-extra`, `app-section-future`, `data-oa-command="job.pick"`, `data-oa-command="job.suggest"`, `data-oa-command="job.stop"`} {
		if strings.Contains(doc, hidden) {
			t.Errorf("the page shows %s", hidden)
		}
	}
	if !inOrder(doc, []string{"app-started", "app-section-state", "app-section-actions", "app-section-prefs", "app-section-files", "app-models"}) {
		t.Error("the sections are out of order")
	}
	logged := rig.log.String()
	for _, want := range []string{"Panel section {id} is a pane", "id=extra", "Panel section {id} has a kind this Panel does not know", "id=future",
		"command {command} has no button", "command=job.pick", "command=job.suggest", "command=job.stop"} {
		if !strings.Contains(logged, want) {
			t.Errorf("no log line %q in %s", want, logged)
		}
	}
	if found := lintPanelPage(doc, loadRawValueShapes(t)); len(found) != 0 {
		t.Errorf("the app page breaks the Panel rules: %v", found)
	}
	sections := doc[strings.Index(doc, `<section id="app-section-state"`):strings.Index(doc, `<section id="app-permissions"`)]
	if found := pageClassViolations(sections + `<script>` + appSectionsScript + `</script>`); len(found) != 0 {
		t.Errorf("the sections break the page class contract: %v", found)
	}

	rec := appPageRead(t, rig.p, "/app/example/section-follow?section=state&instance=inst-a&epoch=e1&revision=r1")
	var follow appFollowReply
	if err := json.Unmarshal(rec.Body.Bytes(), &follow); err != nil || follow.Outcome != "changed" || follow.Revision != "r2" || !strings.Contains(follow.Rows, "<span>1 waiting</span>") {
		t.Fatalf("follow: %d %s", rec.Code, rec.Body)
	}
}

// A button's press is one Call as the bound Panel with a fresh key, the
// section's context and the arguments the schema fixes; a refusal shows its
// reason as Stop does.
func TestAppSectionCommandCallsAndShowsTheRefusal(t *testing.T) {
	rig := useSections(t)
	press := `{"confirm":true,"section":"actions","instance":"inst-a","command":"job.refresh"}`
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
	if reply.Outcome != "applied" || reply.Message != "Refresh <now> is done." {
		t.Fatalf("applied press: %+v", reply)
	}
	rig.gateway.refuse = true
	reply = sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
	if reply.Outcome != "refused" || reply.Message != "Refresh <now> did not run: OpenAbstractions did not allow the Panel to run it." {
		t.Fatalf("refused press: %+v", reply)
	}
	calls, keys := rig.gateway.calls, rig.gateway.keys
	if len(calls) != 2 || keys[0] == "" || keys[0] == keys[1] {
		t.Fatalf("calls %+v keys %v", calls, keys)
	}
	if c := calls[0]; c.Application != sectionsApp || c.Instance != "inst-a" || c.Tool != "job.refresh" || c.Context != "main" || c.Arguments != `{"mode":"quick"}` {
		t.Fatalf("call %+v", c)
	}
	for _, refused := range []string{"job.pick", "job.stop", "job.suggest"} {
		rec := appPagePost(t, rig.p, "/app/example/command", strings.Replace(press, "job.refresh", refused, 1))
		if reply := sectionsReply(t, rec.Body.Bytes()); reply.Outcome != "stale" {
			t.Errorf("%s pressed: %+v", refused, reply)
		}
	}
	if len(rig.gateway.calls) != 2 {
		t.Fatalf("a command without a button was called: %+v", rig.gateway.calls)
	}
}

// A settings change calls ReplaceUser at the user revision, and the page
// reads the new value back.
func TestAppSectionSettingWritesAndReadsBack(t *testing.T) {
	rig := useSections(t)
	rec := appPagePost(t, rig.p, "/app/example/setting", `{"confirm":true,"section":"prefs","key":"example.mode","value":"careful"}`)
	reply := sectionsReply(t, rec.Body.Bytes())
	if reply.Outcome != "applied" || reply.Message != "Saved." || reply.Value != "careful" {
		t.Fatalf("setting: %+v; log: %s", reply, rig.log)
	}
	if strings.Join(rig.config.replaced, ",") != sectionsRevision(0)+"|example.mode" {
		t.Fatalf("ReplaceUser calls %v", rig.config.replaced)
	}
	doc := appPageArrived(t, rig.p)
	if !strings.Contains(doc, `<option value="fast">fast</option><option value="careful" selected>careful</option>`) {
		t.Fatal("the page does not read the new value back")
	}
	rec = appPagePost(t, rig.p, "/app/example/setting", `{"confirm":true,"section":"prefs","key":"other.mode","value":"careful"}`)
	if rec.Code != 400 || len(rig.config.replaced) != 1 {
		t.Fatalf("an undeclared key: %d %s", rec.Code, rec.Body)
	}
}

// Add folder… grants the picker's folder through GrantBoxFolder and shows
// the new grant; Cancel changes nothing.
func TestAppSectionFolderPickGrantsThePickedFolder(t *testing.T) {
	rig := useSections(t)
	picked, titled := "", ""
	rig.p.mu.Lock()
	rig.p.directoryPicker = func(ctx context.Context) (string, error) { titled = win.DirectoryTitle(ctx); return picked, nil }
	rig.p.mu.Unlock()
	add := `{"confirm":true,"section":"files","workspace":"main","read":false}`
	if reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/folder", add).Body.Bytes()); reply.Outcome != "canceled" || len(rig.operator.granted) != 0 {
		t.Fatalf("cancel: %+v %v", reply, rig.operator.granted)
	}
	picked = `D:\Projects\Drawings`
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/folder", add).Body.Bytes())
	if reply.Outcome != "applied" || reply.Message != "Drawings was added." {
		t.Fatalf("pick: %+v", reply)
	}
	if titled != "Choose a folder for Example (read and change)" {
		t.Fatalf("the picker reads %q", titled)
	}
	if strings.Join(rig.operator.granted, ",") != `example|main|D:\Projects\Drawings|off` {
		t.Fatalf("GrantBoxFolder calls %v", rig.operator.granted)
	}
	if !strings.Contains(reply.HTML, `title="D:\Projects\Drawings">Drawings</span><span class="oa-row-caption">Read and change · Picked by you</span>`) {
		t.Fatalf("the section lacks the new grant: %s", reply.HTML)
	}
	doc := appPageArrived(t, rig.p)
	if !strings.Contains(doc, `title="D:\Projects\Drawings">Drawings</span>`) {
		t.Fatal("the page does not show the new grant")
	}
}

// A runtime that answers unknown_method shows the app page without
// sections, with one log line.
func TestAppPageWithoutSectionsOnAnOlderRuntime(t *testing.T) {
	rig := useSections(t)
	rig.operator.old = true
	doc := appPageArrived(t, rig.p)
	if strings.Contains(doc, `data-oa-section=`) || !strings.Contains(doc, `<section id="app-permissions"`) {
		t.Fatal("the page on an older runtime shows a declared section or lacks its permissions")
	}
	if n := strings.Count(rig.log.String(), "ReadPanel answered unknown_method"); n != 1 {
		t.Fatalf("%d log lines for the older runtime: %s", n, rig.log.String())
	}
}

// A declaration that cannot be read answers an error, so the page keeps the
// place and asks again. An app that declares no sections answers none.
func TestAppSectionsThatCannotBeReadAnswerAnError(t *testing.T) {
	rig := useSections(t)
	rig.operator.unread = true
	if rec := appPageRead(t, rig.p, "/app/"+sectionsApp+"/sections"); rec.Code == 200 {
		t.Fatalf("an unreadable declaration answered %d %s", rec.Code, rec.Body)
	}
	rig.operator.unread = false
	if rec := appPageRead(t, rig.p, "/app/other/sections"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"html":""`) {
		t.Fatalf("an app without sections answered %d %s", rec.Code, rec.Body)
	}
}

// The app page arrives while the app's helper has not answered: it names the
// app and holds the place its sections go to.
func TestAppPageArrivesBeforeTheAppsSectionsAnswer(t *testing.T) {
	rig := useSections(t)
	rig.operator.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(rig.operator.hold) })
	t.Cleanup(release)
	arrived := make(chan string, 1)
	go func() {
		arrived <- appPageGet(t, rig.p, "/app/example?k="+appPageKey+"&platform=windows").Body.String()
	}()
	select {
	case doc := <-arrived:
		if !strings.Contains(doc, `data-oa-sections-place data-oa-app="example"`) || !strings.Contains(doc, `<section id="app-permissions"`) {
			t.Fatal("the page lacks its place for the sections or its permissions")
		}
	case <-time.After(appSectionReadBudget / 2):
		release()
		<-arrived
		t.Fatal("the app page waited for the app's sections")
	}
}

// Sections marked setup show in Setup's card for the app; the rest stay on
// the app page. Setup's page carries the script that places them.
func TestSetupCardShowsSetupSections(t *testing.T) {
	rig := useSections(t)
	rec := appPageRead(t, rig.p, "/app/example/sections?place=setup")
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	card := got["html"]
	if !strings.Contains(card, `<section id="setup-section-example.prefs" class="oa-group" data-oa-section="prefs" data-oa-app="example" data-oa-place="setup">`) ||
		!strings.Contains(card, `<option value="fast" selected>fast</option>`) {
		t.Fatalf("the card lacks the setup section: %s", card)
	}
	for _, other := range []string{"section-example.state", "section-example.actions", "section-example.files"} {
		if strings.Contains(card, other) {
			t.Errorf("the card shows %s", other)
		}
	}
	if !strings.Contains(setupPage, "setupAppSections()}") || !strings.Contains(setupPage, "function setupAppSections(){") {
		t.Fatal("Setup does not place the app's setup sections in its card")
	}
	rec = appPageRead(t, rig.p, "/app/unregistered/sections?place=setup")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["html"] != "" {
		t.Fatalf("an app without sections: %d %s", rec.Code, rec.Body)
	}
}

// sectionsRevision is the user record's revision after n writes, in
// editor@2's 64-byte spelling.
func sectionsRevision(n int) string {
	return strings.Repeat(string(rune('a'+n)), 64)
}

// Setup's element ids keep apps apart: an app name may hold "-", and every
// element id inside a section adds "-" and a number to the section's id.
func TestSetupSectionIDsKeepAppsApart(t *testing.T) {
	id := func(app, section string) string {
		s := &appSectionReads{name: app}
		return s.groupID(&registrationwire.PanelSection{ID: section}, appSectionsInSetup)
	}
	long, short := id("a-b-x-1", "status"), id("a-b", "x")
	if long == short+"-1-status" || long == short || short == long+"-1-status" {
		t.Fatalf("%s and %s collide", long, short)
	}
}

// A status block's follows start at least appSectionFollowEvery apart,
// even when the app's app_changes answers at once; the Panel serves at
// most appSectionFollowers follows together.
func TestAppSectionFollowIsPaced(t *testing.T) {
	rig := useSections(t)
	rig.gateway.quiet = true
	follow := "/app/example/section-follow?section=state&instance=inst-b&epoch=e1&revision=r1"
	start := time.Now()
	follows := 0
	for time.Since(start) < 1500*time.Millisecond {
		var reply appFollowReply
		if err := json.Unmarshal(appPageRead(t, rig.p, follow).Body.Bytes(), &reply); err != nil || reply.Outcome != "unchanged" {
			t.Fatalf("follow: %+v %v", reply, err)
		}
		follows++
	}
	rig.gateway.mu.Lock()
	reads := rig.gateway.reads
	rig.gateway.mu.Unlock()
	if follows > 3 || reads > 3 {
		t.Fatalf("%d follows made %d runtime reads in %s", follows, reads, time.Since(start))
	}

	appFollowGate.Lock()
	serving := appFollowGate.serving
	appFollowGate.serving = appSectionFollowers
	appFollowGate.Unlock()
	t.Cleanup(func() { appFollowGate.Lock(); appFollowGate.serving = serving; appFollowGate.Unlock() })
	var reply appFollowReply
	if err := json.Unmarshal(appPageRead(t, rig.p, strings.Replace(follow, "inst-b", "inst-a", 1)).Body.Bytes(), &reply); err != nil || reply.Outcome != "busy" {
		t.Fatalf("a follow past the bound: %+v %v", reply, err)
	}
}

// The first-seen record drops an app's instances once they are no longer
// listed.
func TestAppInstancesFirstSeenForgetsEndedInstances(t *testing.T) {
	appInstancesFirstSeen("pruned", []string{"one", "two"})
	appInstancesFirstSeen("pruned", []string{"two"})
	appInstanceSeen.Lock()
	_, one := appInstanceSeen.first["pruned\x00one"]
	_, two := appInstanceSeen.first["pruned\x00two"]
	appInstanceSeen.Unlock()
	if one || !two {
		t.Fatalf("one kept %v, two kept %v", one, two)
	}
	appInstancesFirstSeen("pruned", nil)
}

// sectionsEnrollment answers the Panel's ReadAgentEnrollment for the app
// with state, beside the in-memory registry; reads counts the reads.
type sectionsEnrollment struct {
	*appPageDirectory
	mu    sync.Mutex
	state applications.AgentEnrollmentState
	reads int
}

func (f *sectionsEnrollment) ReadAgentEnrollment(_ context.Context, name string) (applications.AgentEnrollmentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{Application: name, Program: `C:\Apps\Example\example.exe`, Revision: "r1", State: f.state}}, nil
}

func (f *sectionsEnrollment) SetAgentEnrollment(context.Context, applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	return applications.AgentEnrollmentResult{Outcome: applications.OutcomeForbidden, Reason: "fixture"}, nil
}

// useInputSections declares a commands section with an entity input, a
// folder input and an input whose live schema does not hold its member as
// a required string, and an agent section (ruling 2026-11-28
// adopters-declared-only 2.1 and 2.2). Each instance publishes two hosts.
func useInputSections(t *testing.T) (sectionsRig, *sectionsEnrollment) {
	t.Helper()
	rig := useSections(t)
	declared := registrationwire.PanelManifest{Name: sectionsApp, Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
		{ID: "hosts", Title: "Copies", Kind: registrationwire.PanelSectionKindCommands, Context: "main", Inputs: []registrationwire.PanelInput{
			{Command: "host.use", Member: "host", Source: registrationwire.PanelInputSourceEntity},
			{Command: "host.add", Member: "folder", Source: registrationwire.PanelInputSourceFolder},
			{Command: "host.count", Member: "host", Source: registrationwire.PanelInputSourceEntity}}},
		{ID: "assistant", Title: "Assistant", Kind: registrationwire.PanelSectionKindAgent},
	}}}
	decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
	if err != nil {
		t.Fatal(err)
	}
	rig.operator.manifest = decoded
	rig.gateway.more = []appmodel.CommandSpec{
		{Name: "host.use", Title: "Use", Class: appmodel.CommandClassEdit, OutputSchema: `{"type":"object"}`, Targets: []string{"host"},
			InputSchema: `{"type":"object","properties":{"host":{"type":"string"}},"required":["host"],"additionalProperties":false}`},
		{Name: "host.add", Title: "Add a copy", Class: appmodel.CommandClassEdit, OutputSchema: `{"type":"object"}`, Targets: []string{},
			InputSchema: `{"type":"object","properties":{"folder":{"type":"string"},"kind":{"const":"portable"}},"required":["folder","kind"],"additionalProperties":false}`},
		{Name: "host.count", Title: "Count", Class: appmodel.CommandClassEdit, OutputSchema: `{"type":"object"}`, Targets: []string{"host"},
			InputSchema: `{"type":"object","properties":{"host":{"type":"integer"}},"required":["host"],"additionalProperties":false}`},
	}
	rig.gateway.entities = []appmodel.Entity{{ID: "desk", Kind: "host", Label: "Desktop <copy>", Properties: `{}`}, {ID: "port", Kind: "host", Properties: `{}`}}
	enrollment := &sectionsEnrollment{appPageDirectory: rig.p.setupApps.(*appPageDirectory), state: applications.AgentEnrollmentStateNone}
	rig.p.setupApps = enrollment
	return rig, enrollment
}

// An entity input draws one button per published entity whose kind is in
// the command's targets and sends its id; the press is one Call as the bound
// Panel, the path the gateway marks by_person. An entity the context no
// longer shows runs nothing. A command whose live schema lacks the member as
// a required string has no button, with one log line.
func TestAppSectionEntityInputSendsTheEntity(t *testing.T) {
	rig, _ := useInputSections(t)
	doc := appPageArrived(t, rig.p)
	for _, want := range []string{
		`<span class="oa-row-label">Use</span>`,
		`data-oa-command="host.use" data-oa-instance="inst-a" data-oa-entity="desk" data-status="app-section-hosts-`,
		`>Desktop &lt;copy&gt;</button>`,
		`data-oa-command="host.use" data-oa-instance="inst-a" data-oa-entity="port"`,
		`>port</button>`,
		`data-oa-command="host.add" data-oa-instance="inst-a" data-oa-pick-folder`,
		`>Add a copy…</button>`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if n := strings.Count(doc, `data-oa-entity=`); n != 4 {
		t.Errorf("%d entity buttons for two hosts on two instances", n)
	}
	if strings.Contains(doc, `data-oa-entity="queue"`) || strings.Contains(doc, `data-oa-command="host.count"`) {
		t.Error("the page offers an entity outside the targets or a command it cannot fill")
	}
	if !strings.Contains(rig.log.String(), "command=host.count why=\"its input schema lacks host as a required string") {
		t.Errorf("no log line for host.count: %s", rig.log)
	}
	if found := lintPanelPage(doc, loadRawValueShapes(t)); len(found) != 0 {
		t.Errorf("the app page breaks the Panel rules: %v", found)
	}

	press := `{"confirm":true,"section":"hosts","instance":"inst-a","command":"host.use","entity":"port"}`
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
	if reply.Outcome != "applied" || reply.Message != "Use is done." {
		t.Fatalf("entity press: %+v", reply)
	}
	if len(rig.gateway.calls) != 1 {
		t.Fatalf("calls %+v", rig.gateway.calls)
	}
	if c := rig.gateway.calls[0]; c.Application != sectionsApp || c.Instance != "inst-a" || c.Tool != "host.use" || c.Context != "main" || c.Arguments != `{"host":"port"}` {
		t.Fatalf("call %+v", c)
	}
	for _, other := range []string{"queue", "gone"} {
		reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", strings.Replace(press, `"port"`, `"`+other+`"`, 1)).Body.Bytes())
		if reply.Outcome != "stale" {
			t.Errorf("entity %s: %+v", other, reply)
		}
	}
	if rec := appPagePost(t, rig.p, "/app/example/command", `{"confirm":true,"section":"hosts","instance":"inst-a","command":"job.refresh","entity":"port"}`); rec.Code != 400 {
		t.Errorf("an entity sent to a command without an entity input: %d", rec.Code)
	}
	if len(rig.gateway.calls) != 1 {
		t.Fatalf("a refused press was called: %+v", rig.gateway.calls)
	}
}

// A press sends the revision the page drew: at that revision the command
// runs, and after the app moved on the page says it no longer shows this.
func TestAppSectionCommandSendsTheRevisionItShows(t *testing.T) {
	rig, _ := useInputSections(t)
	doc := appPageArrived(t, rig.p)
	if !strings.Contains(doc, `data-oa-context="main" data-oa-epoch="e1" data-oa-revision="r1"`) {
		t.Fatal("the commands block does not carry the revision it shows")
	}
	press := `{"confirm":true,"section":"hosts","instance":"inst-a","command":"host.use","entity":"port","revision":"r1","context":"main","epoch":"e1"}`
	if reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes()); reply.Outcome != "applied" {
		t.Fatalf("press at the shown revision: %+v", reply)
	}
	if c := rig.gateway.calls[0]; c.ExpectedRevision != "r1" {
		t.Fatalf("the call did not carry the shown revision: %+v", c)
	}
	// The app moved on and still shows the same control: the press runs
	// once more at the revision it shows now.
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", strings.Replace(press, `"r1"`, `"r0"`, 1)).Body.Bytes())
	if reply.Outcome != "applied" || len(rig.gateway.calls) != 3 || rig.gateway.calls[2].ExpectedRevision != "r1" {
		t.Fatalf("press after the app moved on with the control unchanged: %+v, %d calls", reply, len(rig.gateway.calls))
	}
}

// After the app moved on, a press from a page that drew another context, an
// earlier epoch of it or no context at all runs nothing, also in a section
// that names no context.
func TestAppSectionCommandFromAnotherContextOrEpochRunsNothing(t *testing.T) {
	for _, c := range []struct{ name, section, drawn string }{
		{"an earlier epoch", "hosts", `,"context":"main","epoch":"e0"`},
		{"no drawn context", "hosts", ``},
		{"another context in a section without one", "actions", `,"context":"side","epoch":"e1"`},
		{"an earlier epoch in a section without a context", "actions", `,"context":"main","epoch":"e0"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, _ := useInputSections(t)
			if c.section == "actions" {
				declared := registrationwire.PanelManifest{Name: sectionsApp, Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
					{ID: "actions", Title: "Actions", Kind: registrationwire.PanelSectionKindCommands}}}}
				decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
				if err != nil {
					t.Fatal(err)
				}
				rig.operator.manifest = decoded
			}
			command, entity := "host.use", `,"entity":"port"`
			if c.section == "actions" {
				command, entity = "job.refresh", ""
			}
			press := `{"confirm":true,"section":"` + c.section + `","instance":"inst-a","command":"` + command + `"` + entity + `,"revision":"r0"` + c.drawn + `}`
			reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
			if reply.Outcome != "stale" || len(rig.gateway.calls) != 1 {
				t.Fatalf("press drawn from %s: %+v, %d calls", c.name, reply, len(rig.gateway.calls))
			}
		})
	}
}

// After the app moved on, a control whose label, or whose target under the
// same label, changed runs nothing, and the page says so.
func TestAppSectionCommandChangedAfterTheAppMovedOnRunsNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		entity string
		moved  func(g *sectionsGateway)
	}{
		{"another label", "port", func(g *sectionsGateway) { g.more[0].Title = "Use now" }},
		{"another target under the same label", "desk", func(g *sectionsGateway) {
			g.entities[0] = appmodel.Entity{ID: "desk-2", Kind: "host", Label: "Desktop <copy>", Properties: `{}`}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, _ := useInputSections(t)
			rig.gateway.moved = c.moved
			press := `{"confirm":true,"section":"hosts","instance":"inst-a","command":"host.use","entity":"` + c.entity + `","revision":"r0","context":"main","epoch":"e1"}`
			reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
			if reply.Outcome != "stale" || reply.Message != "It no longer shows this; nothing was run." || len(rig.gateway.calls) != 1 {
				t.Fatalf("press after the control changed: %+v, %d calls", reply, len(rig.gateway.calls))
			}
		})
	}
}

// A section that names no context shows the revision of the context a call
// without one runs in, and a press sends it.
func TestAppSectionWithoutAContextSendsTheRevisionItShows(t *testing.T) {
	rig := useSections(t)
	declared := registrationwire.PanelManifest{Name: sectionsApp, Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
		{ID: "actions", Title: "Actions", Kind: registrationwire.PanelSectionKindCommands}}}}
	decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
	if err != nil {
		t.Fatal(err)
	}
	rig.operator.manifest = decoded
	doc := appPageArrived(t, rig.p)
	if !strings.Contains(doc, `data-oa-context="main" data-oa-epoch="e1" data-oa-revision="r1"`) {
		t.Fatal("the commands block does not carry the revision it shows")
	}
	press := `{"confirm":true,"section":"actions","instance":"inst-a","command":"job.refresh","revision":"r1"}`
	if reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes()); reply.Outcome != "applied" {
		t.Fatalf("press at the shown revision: %+v", reply)
	}
	if c := rig.gateway.calls[0]; c.ExpectedRevision != "r1" || c.Context != "" {
		t.Fatalf("the call did not carry the shown revision: %+v", c)
	}
}

// The host row shows Connect like any declared command: the core names no
// app's command, and the app's own by_person check decides who may call it.
func TestAppSectionsShowConnectOnTheHostRow(t *testing.T) {
	rig, _ := useInputSections(t)
	hosts := &rig.operator.manifest.Panel.Sections[0]
	hosts.Setup = true
	hosts.Commands = []string{"host.connect", "host.use", "host.add"}
	hosts.Inputs = append(hosts.Inputs, registrationwire.PanelInput{
		Command: "host.connect", Member: "host", Source: registrationwire.PanelInputSourceEntity,
	})
	connect := rig.gateway.more[0]
	connect.Name, connect.Title, connect.Class = "host.connect", "Connect", appmodel.CommandClassCommit
	rig.gateway.more = append(rig.gateway.more, connect)

	app := appPageArrived(t, rig.p)
	setupCard := appPageRead(t, rig.p, "/app/example/sections?place=setup")
	var card struct {
		HTML string `json:"html"`
	}
	if setupCard.Code != 200 || json.Unmarshal(setupCard.Body.Bytes(), &card) != nil {
		t.Fatalf("Setup %d %s", setupCard.Code, setupCard.Body.String())
	}
	for place, html := range map[string]string{"Apps": app, "Setup": card.HTML} {
		if !strings.Contains(html, `data-oa-command="host.connect"`) ||
			!strings.Contains(html, `data-oa-command="host.use"`) ||
			!strings.Contains(html, `data-oa-command="host.add"`) {
			t.Errorf("%s offered the wrong commands", place)
		}
	}

	press := `{"confirm":true,"section":"hosts","instance":"inst-a","command":"host.connect","entity":"port"}`
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
	if len(rig.gateway.calls) != 1 {
		t.Fatalf("Connect: %+v, calls %+v", reply, rig.gateway.calls)
	}
	if c := rig.gateway.calls[0]; c.Tool != "host.connect" || c.Instance != "inst-a" || c.Arguments != `{"host":"port"}` {
		t.Fatalf("Connect called %+v", c)
	}
}

// A commands section that lists its commands shows only those, in the
// list's order, and a press on a command it leaves out runs nothing (ruling
// 2026-11-28 adopters-declared-only amendment B).
func TestAppSectionCommandListShowsOnlyItsCommandsInOrder(t *testing.T) {
	rig, _ := useInputSections(t)
	declared := registrationwire.PanelManifest{Name: sectionsApp, Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
		{ID: "hosts", Title: "Copies", Kind: registrationwire.PanelSectionKindCommands, Context: "main",
			Inputs:   []registrationwire.PanelInput{{Command: "host.add", Member: "folder", Source: registrationwire.PanelInputSourceFolder}},
			Commands: []string{"host.add", "job.refresh"}},
	}}}
	decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
	if err != nil || len(decoded.Panel.Sections[0].Commands) != 2 {
		t.Fatalf("the list does not survive the schema: %+v %v", decoded, err)
	}
	rig.operator.manifest = decoded
	doc := appPageArrived(t, rig.p)
	add := strings.Index(doc, `data-oa-command="host.add" data-oa-instance="inst-a"`)
	refresh := strings.Index(doc, `data-oa-command="job.refresh" data-oa-instance="inst-a"`)
	if add < 0 || refresh < 0 || add > refresh {
		t.Errorf("the listed commands are missing or out of order (host.add at %d, job.refresh at %d)", add, refresh)
	}
	for _, hidden := range []string{"host.use", "job.stop", "job.pick", "host.count"} {
		if strings.Contains(doc, `data-oa-command="`+hidden+`"`) {
			t.Errorf("the page shows %s, which the section does not list", hidden)
		}
	}
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", `{"confirm":true,"section":"hosts","instance":"inst-a","command":"host.use","entity":"port"}`).Body.Bytes())
	if reply.Outcome != "stale" || len(rig.gateway.calls) != 0 {
		t.Fatalf("a press on an unlisted command: %+v, calls %+v", reply, rig.gateway.calls)
	}
}

// A folder input's press opens the native folder picker in the Panel and
// sends the picked path with the members the schema fixes; Cancel runs
// nothing.
func TestAppSectionFolderInputSendsThePick(t *testing.T) {
	rig, _ := useInputSections(t)
	picked, titled := "", ""
	rig.p.mu.Lock()
	rig.p.directoryPicker = func(ctx context.Context) (string, error) { titled = win.DirectoryTitle(ctx); return picked, nil }
	rig.p.mu.Unlock()
	press := `{"confirm":true,"section":"hosts","instance":"inst-b","command":"host.add"}`
	if reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes()); reply.Outcome != "canceled" || len(rig.gateway.calls) != 0 {
		t.Fatalf("cancel: %+v %+v", reply, rig.gateway.calls)
	}
	picked = `D:\Copies\Comfy`
	reply := sectionsReply(t, appPagePost(t, rig.p, "/app/example/command", press).Body.Bytes())
	if reply.Outcome != "applied" || reply.Message != "Add a copy is done." {
		t.Fatalf("pick: %+v", reply)
	}
	if titled != "Choose a folder for Example (Add a copy)" {
		t.Fatalf("the picker reads %q", titled)
	}
	if len(rig.gateway.calls) != 1 {
		t.Fatalf("calls %+v", rig.gateway.calls)
	}
	if c := rig.gateway.calls[0]; c.Instance != "inst-b" || c.Tool != "host.add" || c.Context != "main" || c.Arguments != `{"folder":"D:\\Copies\\Comfy","kind":"portable"}` {
		t.Fatalf("call %+v", c)
	}
}

// The folder picker's title carries at most 60 characters of the app's
// command title.
func TestAppInputPickerTitleCapsTheCommand(t *testing.T) {
	long := strings.Repeat("Add a very long copy ", 10)
	got := appInputPickerTitle("Example", "example", long)
	want := "Choose a folder for Example (" + string([]rune(strings.TrimSpace(long))[:59]) + "…)"
	if got != want {
		t.Fatalf("title %q, want %q", got, want)
	}
	if got := appInputPickerTitle("", "example", "Add\n a copy"); got != "Choose a folder for example (Add a copy)" {
		t.Fatalf("short title %q", got)
	}
}

// An app's own page shows no Assistant identity group, also for an app
// whose manifest declares an agent section.
func TestAppSectionAgentShowsNoAssistantIdentityOnThePage(t *testing.T) {
	rig, enrollment := useInputSections(t)
	enrollment.state = applications.AgentEnrollmentStatePending
	doc := appPageArrived(t, rig.p)
	if strings.Contains(doc, "Assistant identity") || strings.Contains(doc, `id="app-agent-identity"`) {
		t.Error("the app page shows Assistant identity")
	}
	if !strings.Contains(doc, `id="app-section-hosts"`) {
		t.Error("the other declared sections are gone")
	}
}

// The page's own reads require the read permit, so showing a page raises no
// question. A command the person runs carries no such option.
func TestAppPageReadsRequireReadPermit(t *testing.T) {
	rig := useSections(t)
	appPageArrived(t, rig.p)
	appPageRead(t, rig.p, "/app/example/section-follow?section=state&instance=inst-a&epoch=e1&revision=r1")
	rig.gateway.mu.Lock()
	defer rig.gateway.mu.Unlock()
	if rig.gateway.reads == 0 || rig.gateway.asking != 0 || !rig.gateway.followed {
		t.Fatalf("%d page reads, %d without require_read_permit, followed %v", rig.gateway.reads, rig.gateway.asking, rig.gateway.followed)
	}
}

// A page read the person's permissions refuse says so once a block, with no
// rows, nothing to follow and no tested line.
func TestAppPageShowsTurnedOffLineOnNotPermitted(t *testing.T) {
	rig := useSections(t)
	rig.gateway.off = true
	doc := appPageArrived(t, rig.p)
	for _, id := range []string{"state", "actions"} {
		_, section, found := strings.Cut(doc, `<section id="app-section-`+id+`"`)
		section, _, _ = strings.Cut(section, `</section>`)
		if !found || !strings.Contains(section, "Reading Example is turned off in Permissions.") {
			t.Errorf("section %s does not say that reading is turned off: %s", id, section)
		}
		for _, not := range []string{"data-oa-follow", "unavailable right now", "Waiting &lt;jobs&gt;"} {
			if strings.Contains(section, not) {
				t.Errorf("section %s shows %q", id, not)
			}
		}
	}
}

func TestAppPageTestedLineHiddenWhenVersionUnreadable(t *testing.T) {
	rig, _ := useInputSections(t)
	declared := *rig.operator.manifest
	declared.AgentHost = &registrationwire.AgentHost{Program: `Programs\example\host.exe`, Signer: strings.Repeat("ab", 32),
		Tested: &registrationwire.TestedVersions{Lowest: "1.0", Highest: "1.4"}}
	decoded, err := registrationwire.DecodePanelManifest(registrationwire.EncodePanelManifest(&declared))
	if err != nil {
		t.Fatal(err)
	}
	rig.operator.manifest = decoded
	rig.gateway.off = true
	if doc := appPageArrived(t, rig.p); strings.Contains(doc, "Tested with") {
		t.Error("a version nobody could read shows a tested line")
	}
}
