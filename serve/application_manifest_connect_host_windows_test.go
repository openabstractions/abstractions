package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// A manifest's complete on host:modelhost becomes a rule pinned to the model
// host's published binding. A host edit in flight, such as the model host
// gaining its first model, withdraws that binding until its refresh
// publishes. Connect decides again after the publication, through the
// runtime's rights recovery wait, within the caller's budget.
func TestConnectWritesAHostRuleAfterAHostEditPublishes(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "chat-check.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "chat-check"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == run.subject }); err != nil {
		t.Fatal(err)
	}
	const binding = "provider:modelhost-fixture"
	served := hostBindingView{"modelhost": {binding: binding, serving: true}}
	bindings := &runtimeHostBindings{recovery: make(chan struct{}, 1)}
	bindings.current.Store(&hostBindingPublication{view: served})
	r.policy.CurrentHostBinding = bindings.currentHostBinding
	if err := r.policy.AdoptHostBindings(run.ctx, map[string]string{"modelhost": binding}); err != nil {
		t.Fatal(err)
	}
	manifest := starterManifest(starterRequest(grants.CompleteAction, `"host:modelhost"`))
	manifest.Name = run.application()
	manifest.Title = "Chat check"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	questions := &runtimeAsks{}
	questions.tierFacts = grants.TierFacts{LocalServer: func(name string) bool { return name == "modelhost" }}
	gateway := &applicationV3Gateway{directory: run.d, policy: r, asks: questions}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.RegisterAction(grants.CompleteAction); err != nil {
		t.Fatal(err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	recovery, stopRecovery := startInferenceRightsRecovery(r, bindings)
	defer stopRecovery()
	r.rightsRecovery = recovery
	admit := func() error { return nil }
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	ctx, cancel := testWaitContext(t, run.ctx)
	defer cancel()
	// The host edit begins before Connect and publishes once Connect's
	// refused decision asks the bindings to recover.
	if bindings.fence(1) == nil {
		t.Fatal("the host edit could not begin")
	}
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		select {
		case <-bindings.recovery:
		case <-ctx.Done():
			return
		}
		bindings.fence(-1)
		bindings.current.Store(&hostBindingPublication{view: served})
		bindings.hostBindingPublished()
	}()
	result := gateway.connectManifest(ctx, run.f.panel, request, admit)
	cancel()
	<-refreshed
	if result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	if read := r.policy.ReadRule(run.subject, grants.CompleteAction, "host:modelhost"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("complete on host:modelhost: %+v", read)
	}
}

// An app registration write withdraws the host binding view, since a
// registration can carry a host. Once the write ends the view is read and
// published again through the runtime's recovery. Connect's revision hold
// reads the registration and writes none, so the view stays in force for the
// host rule Connect pins to it. The directory and Rights share one owner of
// the view, as the runtime composes them; the recovery's refresh reads the
// unchanged model host.
func TestConnectKeepsTheHostBindingViewItPinsTo(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "chat-check.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "chat-check"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == run.subject }); err != nil {
		t.Fatal(err)
	}
	const binding = "provider:modelhost-fixture"
	served := func() *hostBindingPublication {
		return &hostBindingPublication{view: hostBindingView{"modelhost": {binding: binding, serving: true}}, adopted: true}
	}
	bindings := &runtimeHostBindings{recovery: make(chan struct{}, 1), adopted: true}
	bindings.current.Store(served())
	run.d.hostBindingOwner.Store(&runtimeProviders{hostBindings: bindings})
	r.policy.CurrentHostBinding = bindings.currentHostBinding
	if err := r.policy.AdoptHostBindings(run.ctx, map[string]string{"modelhost": binding}); err != nil {
		t.Fatal(err)
	}
	recovering, stopRecovering := context.WithCancel(run.ctx)
	recovered := make(chan struct{})
	go func() {
		defer close(recovered)
		bindings.recover(recovering, func(context.Context) {
			bindings.current.Store(served())
			bindings.hostBindingPublished()
		})
	}()
	defer func() { stopRecovering(); <-recovered }()
	manifest := starterManifest(starterRequest(grants.CompleteAction, `"host:modelhost"`))
	manifest.Name = run.application()
	manifest.Title = "Chat check"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	questions := &runtimeAsks{}
	questions.tierFacts = grants.TierFacts{LocalServer: func(name string) bool { return name == "modelhost" }}
	gateway := &applicationV3Gateway{directory: run.d, policy: r, asks: questions}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.RegisterAction(grants.CompleteAction); err != nil {
		t.Fatal(err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	// The Panel's budget bounds each wait: a view no one republishes, or
	// a Connect that withdraws the view it reads, ends there.
	ctx, cancel := testWaitContext(t, run.ctx)
	defer cancel()
	for {
		changed := bindings.hostBindingChanged()
		if bindings.current.Load().hostRightsReady() {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal("the registration writes left the host binding view unpublished")
		}
	}
	recovery, stopRecovery := startInferenceRightsRecovery(r, bindings)
	defer stopRecovery()
	r.rightsRecovery = recovery
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	if result := gateway.connectManifest(ctx, run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	if read := r.policy.ReadRule(run.subject, grants.CompleteAction, "host:modelhost"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("complete on host:modelhost: %+v", read)
	}
}

// deferredConnect is a registered app whose manifest asks for chat on a
// model host the runtime has not declared yet.
type deferredConnect struct {
	run      *connectRun
	r        *runtimeRights
	gateway  *applicationV3Gateway
	entry    applicationV3Registration
	bindings *runtimeHostBindings
	declared atomic.Bool
}

func newDeferredConnect(t *testing.T, requests ...registration.RequestedPermission) *deferredConnect {
	t.Helper()
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "chat-check.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "chat-check"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == run.subject }); err != nil {
		t.Fatal(err)
	}
	fx := &deferredConnect{run: run, r: r}
	fx.bindings = &runtimeHostBindings{recovery: make(chan struct{}, 1), adopted: true}
	fx.bindings.current.Store(&hostBindingPublication{view: hostBindingView{}, adopted: true})
	r.policy.CurrentHostBinding = fx.bindings.currentHostBinding
	if err := r.policy.AdoptHostBindings(run.ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	manifest := starterManifest(requests...)
	manifest.Name = run.application()
	manifest.Title = "Chat check"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	questions := &runtimeAsks{}
	questions.tierFacts = grants.TierFacts{LocalServer: func(name string) bool { return name == "modelhost" && fx.declared.Load() }}
	fx.gateway = &applicationV3Gateway{directory: run.d, policy: r, asks: questions}
	if err := run.d.attachApplicationV3(run.ctx, fx.gateway.decoder); err != nil {
		t.Fatal(err)
	}
	for _, request := range requests {
		if err := r.policy.RegisterAction(request.Action); err != nil {
			t.Fatal(err)
		}
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	fx.entry = run.registerSelf(t)
	return fx
}

// start begins the runtime's pending Connects as a runtime start does, with
// the watcher that applies them.
func (fx *deferredConnect) start(t *testing.T) {
	t.Helper()
	fx.gateway.pending = startPendingConnects(fx.run.d.dir, func(err error) { t.Error(err) })
	recovery, stopRecovery := startInferenceRightsRecovery(fx.r, fx.bindings)
	fx.r.rightsRecovery = recovery
	watched := make(chan struct{})
	go func() { defer close(watched); fx.gateway.watchPendingConnects(t.Context(), recovery) }()
	t.Cleanup(func() { stopRecovery(); <-watched })
}

// declare has the runtime declare the model host and publish its binding.
func (fx *deferredConnect) declare() {
	fx.declared.Store(true)
	fx.bindings.current.Store(&hostBindingPublication{view: hostBindingView{"modelhost": {binding: "provider:modelhost-fixture", serving: true}}, adopted: true})
	fx.bindings.hostBindingPublished()
}

// awaitChat waits until the app's chat on the model host is permitted.
func (fx *deferredConnect) awaitChat(t *testing.T, ctx context.Context) {
	t.Helper()
	changed := make(chan struct{}, 1)
	remove := fx.r.policy.OnChange(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	defer remove()
	for fx.r.policy.Decide(fx.run.subject, grants.CompleteAction, "host:modelhost").Outcome != rwire.DecisionOutcomePermitted {
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("the deferred chat rule was not written once the model host was declared: %+v",
				fx.r.policy.ReadRule(fx.run.subject, grants.CompleteAction, "host:modelhost"))
		}
	}
}

func (fx *deferredConnect) pendingCount() int {
	fx.gateway.pending.mu.Lock()
	defer fx.gateway.pending.mu.Unlock()
	return len(fx.gateway.pending.entries)
}

// The person presses Connect right after install, before the runtime has
// declared the model host its manifest's chat request names. Connect
// answers unchanged and the runtime holds the app's chat connection. Once a
// host binding publication brings the model host as a local server, the
// runtime applies that Connect for the same registration, and the app's chat
// on the model host is permitted.
func TestConnectBeforeTheModelHostIsDeclaredAppliesOnceItIs(t *testing.T) {
	fx := newDeferredConnect(t, starterRequest(grants.CompleteAction, `"host:modelhost"`))
	fx.start(t)
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	request := applications.ChangeRequest{Application: fx.run.application(), ExpectedRevision: fx.entry.Revision}
	if result := fx.gateway.connectManifest(ctx, fx.run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect before the model host is declared: %+v", result)
	}
	if fx.pendingCount() != 1 {
		t.Fatal("Connect held no pending chat connection")
	}
	if _, err := os.Stat(filepath.Join(fx.run.d.dir, connectPendingFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the pending Connect was saved to a file: %v", err)
	}
	if got := fx.r.policy.Decide(fx.run.subject, grants.CompleteAction, "host:modelhost"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("chat on an undeclared model host was permitted")
	}
	fx.declare()
	fx.awaitChat(t, ctx)
	eventuallyInTest(t, "the applied Connect leaving the pending Connects", func() bool { return fx.pendingCount() == 0 })
}

// An app asks for notifications and for chat on the model host. The person
// presses Connect before the host is declared: the notification rule is
// written and the chat rule is deferred. Once the host is declared, the chat
// rule alone joins the same Connect's receipt. Taking the Connect back
// removes both.
func TestADeferredChatRuleJoinsItsConnectReceipt(t *testing.T) {
	fx := newDeferredConnect(t,
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
	)
	fx.start(t)
	app := fx.run.application()
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	held := func() int {
		t.Helper()
		n, err := fx.r.policy.ConnectReceiptHeld(ctx, app, standingReceipt(t, fx.r, app))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	request := applications.ChangeRequest{Application: app, ExpectedRevision: fx.entry.Revision}
	if result := fx.gateway.connectManifest(ctx, fx.run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect before the model host is declared: %+v", result)
	}
	if read := fx.r.policy.ReadRule(fx.run.subject, grants.NotificationPostAction, "account"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("notifications after Connect: %+v", read)
	}
	if got := fx.r.policy.Decide(fx.run.subject, grants.CompleteAction, "host:modelhost"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("chat on an undeclared model host was permitted")
	}
	if n := held(); n != 1 {
		t.Fatalf("the receipt holds %d rules before the host is declared, want 1", n)
	}

	fx.declare()
	fx.awaitChat(t, ctx)
	if n := held(); n != 2 {
		t.Fatalf("the receipt holds %d rules after the host is declared, want 2", n)
	}
	eventuallyInTest(t, "the written chat rule leaving the pending Connects", func() bool { return fx.pendingCount() == 0 })

	removed, err := fx.r.policy.RemoveConnectRules(ctx, app, standingReceipt(t, fx.r, app), fx.r.self(), func() error { return nil })
	if err != nil || len(removed) != 2 {
		t.Fatalf("taking the Connect back removed %+v, %v; want both rules", removed, err)
	}
	for _, rule := range [][2]string{{grants.NotificationPostAction, "account"}, {grants.CompleteAction, "host:modelhost"}} {
		if read := fx.r.policy.ReadRule(fx.run.subject, rule[0], rule[1]); read.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("%s after taking the Connect back: %+v", rule[0], read)
		}
	}
}

// joinLineSink records activity lines and, at the line that joins rules to
// an earlier Connect, whether the chat rule was already in force.
type joinLineSink struct {
	mu      sync.Mutex
	before  func() bool
	joined  int
	written bool
	count   string
	digest  string
}

func (s *joinLineSink) Write(r logstore.Record) error {
	if r.Attrs["oa_event"] != grants.ConnectActivityAddEvent {
		return nil
	}
	written := s.before()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.joined++
	s.written = s.written || written
	s.count, s.digest = r.Attrs["count"], r.Attrs[grants.ConnectActivityDigest]
	return nil
}

func (s *joinLineSink) Close() error { return nil }

// The rules that join an earlier Connect are in its Undo record before they
// are written: the joining line is in the activity history while the chat
// rule is not yet in force.
func TestRulesJoinTheConnectUndoBeforeTheyAreWritten(t *testing.T) {
	fx := newDeferredConnect(t,
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
	)
	fx.start(t)
	app := fx.run.application()
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	sink := &joinLineSink{before: func() bool {
		return fx.r.policy.ReadRule(fx.run.subject, grants.CompleteAction, "host:modelhost").Outcome == rwire.RuleReadOutcomeFound
	}}
	fx.r.elevated.mu.Lock()
	fx.r.elevated.logs = sink
	fx.r.elevated.mu.Unlock()
	request := applications.ChangeRequest{Application: app, ExpectedRevision: fx.entry.Revision}
	if result := fx.gateway.connectManifest(ctx, fx.run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect before the model host is declared: %+v", result)
	}
	fx.declare()
	fx.awaitChat(t, ctx)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.joined != 1 || sink.written {
		t.Fatalf("joining lines %d, the chat rule in force at the line: %v", sink.joined, sink.written)
	}
	if sink.count != "1" || sink.digest == "" {
		t.Fatalf("the joining line counts %q rules with digest %q; want the one chat rule it writes and a digest", sink.count, sink.digest)
	}
}

// The person presses Connect before the model host is declared, then
// Connect again, and takes the second Connect back. The chat rule the
// Connects deferred leaves with it: declaring the host later grants nothing.
func TestRepeatedConnectThenUndoWithdrawsDeferredRules(t *testing.T) {
	fx := newDeferredConnect(t,
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
	)
	fx.start(t)
	app := fx.run.application()
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	request := applications.ChangeRequest{Application: app, ExpectedRevision: fx.entry.Revision}
	for _, act := range []string{"first", "repeated"} {
		if result := fx.gateway.connectManifest(ctx, fx.run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
			t.Fatalf("%s Connect: %+v", act, result)
		}
	}
	receipt := standingReceipt(t, fx.r, app)
	if removed, err := fx.r.policy.RemoveConnectRules(ctx, app, receipt, fx.r.self(), func() error { return nil }); err != nil || len(removed) != 1 {
		t.Fatalf("taking the Connect back removed %+v, %v; want the notification rule", removed, err)
	}
	fx.declare()
	eventuallyInTest(t, "the withdrawn Connect leaving the pending Connects", func() bool { return fx.pendingCount() == 0 })
	if got := fx.r.policy.Decide(fx.run.subject, grants.CompleteAction, "host:modelhost"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("chat was permitted after the Connect was taken back: %+v", fx.r.policy.ReadRule(fx.run.subject, grants.CompleteAction, "host:modelhost"))
	}
}

// Another program writes connect-pending.json naming a registered app, its
// current revision and its chat request, and the person never pressed
// Connect. The runtime deletes the file at start, and declaring the model
// host grants the app nothing.
func TestAPlantedPendingConnectFileGrantsNothing(t *testing.T) {
	fx := newDeferredConnect(t, starterRequest(grants.CompleteAction, `"host:modelhost"`))
	planted := filepath.Join(fx.run.d.dir, connectPendingFile)
	body, err := json.Marshal(map[string]any{fx.run.application(): map[string]any{
		"revision": fx.entry.Revision, "held": 0,
		"rules": []map[string]string{{"action": grants.CompleteAction, "resource": "host:modelhost"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planted, body, 0o600); err != nil {
		t.Fatal(err)
	}
	fx.gateway.pending = startPendingConnects(fx.run.d.dir, func(err error) { t.Error(err) })
	if _, err := os.Stat(planted); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the start kept the planted pending Connect file: %v", err)
	}
	fx.declare()
	fx.gateway.applyPendingConnects(fx.run.ctx)
	if fx.pendingCount() != 0 {
		t.Fatal("the planted file became a pending Connect")
	}
	if read := fx.r.policy.ReadRule(fx.run.subject, grants.CompleteAction, "host:modelhost"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the planted file granted chat: %+v", read)
	}
}

// Publish damage and replacement back to back with the watcher stopped.
// Also run a copy a worker took before publication.
func TestQueuedConnectDoesNotPassThroughDamage(t *testing.T) {
	fx := newDeferredConnect(t, starterRequest(grants.CompleteAction, `"host:modelhost"`))
	g, b := fx.gateway, fx.bindings
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	recovery, stop := startInferenceRightsRecovery(fx.r, b)
	defer stop()
	fx.r.rightsRecovery = recovery
	g.pending = startPendingConnects(fx.run.d.dir, func(err error) { t.Error(err) })
	b.connects.Store(g.pending)
	b.rights = fx.r
	b.router = router.New()
	fx.r.policy.HostDamaged = b.hostDamaged
	p, _, _ := registry3LegacyFixture(t)
	p.hostBindings = b
	g.asks.tierFacts.LocalServer = func(name string) bool {
		for _, host := range b.router.Hosts() {
			if name == host.Name {
				return true
			}
		}
		return false
	}
	request := applications.ChangeRequest{Application: fx.run.application(), ExpectedRevision: fx.entry.Revision}
	connect := func() applications.ConnectOutcome {
		return g.connectManifest(ctx, fx.run.f.panel, request, ctx.Err).Outcome
	}
	if got := connect(); got != applications.ConnectOutcomeUnchanged {
		t.Fatal(got)
	}
	copied, ok := pendingEntry(g, request.Application)
	if !ok {
		t.Fatal("missing deferred request")
	}
	registry3WriteLegacy(t, p.installation, newHostFile(iwire.HostEntry{Name: "modelhost", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fallback.fixture.invalid"}, declaredByOperator))
	if err := os.WriteFile(filepath.Join(p.dir, "modelhost.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if fx.pendingCount() != 0 {
		t.Fatal("queued Connect survived damage publication")
	}
	if got := connect(); got != applications.ConnectOutcomeUnavailable || fx.pendingCount() != 0 {
		t.Fatalf("damaged target: %v, queued %d", got, fx.pendingCount())
	}
	registry3WriteLegacy(t, p.dir, newHostFile(iwire.HostEntry{Name: "modelhost", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://other.fixture.invalid"}, declaredByOperator))
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if !g.asks.tierFacts.LocalServer("modelhost") {
		t.Fatal("replacement missing")
	}
	g.applyPendingConnects(ctx)
	g.applyManifestConnectFor(ctx, request, ctx.Err, nil, &copied)
	if got := fx.r.policy.ReadRule(fx.run.subject, grants.CompleteAction, "host:modelhost"); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("replacement received queued consent: %+v", got)
	}
}

// A Connect whose chat rule waits for the model host is applied later in
// the background. The pin moved to a new image in between, by the
// person's answer. The background apply leaves the pin and the permits as
// they were: only the run the person started moves them.
func TestAPendingConnectAppliedAfterThePinMovedLeavesIt(t *testing.T) {
	fx := newDeferredConnect(t,
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
	)
	fx.start(t)
	app := fx.run.application()
	ctx, cancel := testWaitContext(t, fx.run.ctx)
	defer cancel()
	request := applications.ChangeRequest{Application: app, ExpectedRevision: fx.entry.Revision}
	if result := fx.gateway.connectManifest(ctx, fx.run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	connected := fx.r.policy.PinOf(ctx, fx.run.subject).Digest
	manifest := starterManifest(starterRequest(grants.NotificationPostAction, `"account"`))
	manifest.Name, manifest.Title = app, "Chat check next"
	next := manifestPE(registration.EncodeManifest(manifest), false)
	sum := sha256.Sum256(next)
	nextImage := hex.EncodeToString(sum[:])
	if err := os.Rename(fx.run.program, fx.run.program+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fx.run.program, next, 0o600); err != nil {
		t.Fatal(err)
	}
	if moved, err := fx.r.policy.ResolveChangedProgram(ctx, fx.run.subject, connected, nextImage); err != nil || !moved {
		t.Fatalf("the person's Keep did not move the pin: %v, %v", moved, err)
	}
	if fx.pendingCount() != 1 {
		t.Fatalf("pending Connects: %d, want the Connect's chat rule waiting", fx.pendingCount())
	}
	// The connected image X stands at the place again while the pin names Y:
	// the background run reads X as the held image, and only its own
	// condition keeps it from moving the pin back to X.
	if err := os.Rename(fx.run.program, fx.run.program+".next"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fx.run.program+".previous", fx.run.program); err != nil {
		t.Fatal(err)
	}
	before := fx.r.policy.Decide(fx.run.subject, grants.NotificationPostAction, "account").Outcome
	fx.declare()
	fx.gateway.applyPendingConnects(ctx)
	if got := fx.r.policy.PinOf(ctx, fx.run.subject).Digest; got != nextImage {
		t.Fatalf("the background apply moved the pin from %s to %s", nextImage, got)
	}
	if got := fx.r.policy.Decide(fx.run.subject, grants.NotificationPostAction, "account").Outcome; got != before {
		t.Fatalf("the background apply changed the decision from %v to %v", before, got)
	}
}
