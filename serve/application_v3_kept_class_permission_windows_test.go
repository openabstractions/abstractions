package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	cas "github.com/openabstractions/abstraction-cas/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The kept-class permission follows the manifest's RequestedPermission, never
// the application's name (ruling 49.4): ComfyUI's graph.edit and a second
// application's canvas.edit take the same exact Allow, and ComfyUI's name
// with the same command and no request takes the edit class's grant.

// lockedSaveCaller is the answering caller of the locked-save case: its
// deadline passes once the fixture holds the Book lock the save's second pin
// waits for, however long preparation took before it.
type lockedSaveCaller struct {
	context.Context
	deadline time.Time
	passed   chan struct{}
	once     sync.Once
}

func (c *lockedSaveCaller) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *lockedSaveCaller) Done() <-chan struct{}       { return c.passed }
func (c *lockedSaveCaller) Err() error {
	select {
	case <-c.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// pass ends the caller's wait as its deadline would.
func (c *lockedSaveCaller) pass() { c.once.Do(func() { close(c.passed) }) }

func TestNativeKeptClassAllowAndRevocation(t *testing.T) {
	for _, tc := range []struct {
		name, title, command, kind string
		declared                   bool
		checkPreSave               bool
	}{
		{"comfyui", "ComfyUI", "graph.edit", "graph", true, true},
		{"sketchpad", "Sketchpad", "canvas.edit", "canvas", true, false},
		{"comfyui", "ComfyUI", "graph.edit", "graph", false, false},
	} {
		t.Run(tc.name+"/"+strconv.FormatBool(tc.declared), func(t *testing.T) {
			testKeptClassAllowAndRevocation(t, tc.name, tc.title, tc.command, tc.kind, tc.declared, tc.checkPreSave)
		})
	}
}

func testKeptClassAllowAndRevocation(t *testing.T, name, title, command, kind string, declared, checkPreSave bool) {
	ctx := t.Context()
	f, permission := agentOpenFixture(t, appmodel.CommandClassReveal, false)
	d, a := f.g.directory, permission.a
	reportFailure := errors.New("fixture checked kept Allow report failed")
	var diagnostic atomic.Pointer[string]
	if checkPreSave {
		report := a.report
		a.report = func(err error) {
			if report != nil {
				report(err)
			}
			message := err.Error()
			if strings.Contains(message, reportFailure.Error()) {
				diagnostic.Store(&message)
			}
		}
	}
	a.rights.applications = d
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	a.rights.policy.Definitions = catalog
	// The runtime's Book records where the rights audit stands at each answer
	// (newRuntimeAsks); an earlier Undo is then never read as a later decision.
	a.book.SetAuditSeq(func() (uint64, string, error) { return a.rights.policy.AuditMark(context.Background()) })
	d.mu.Lock()
	lease := d.instances[f.instance]
	d.mu.Unlock()
	if out := d.remove(ctx, f.subject, "fixture"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	if err := d.attachApplicationV3(ctx, f.g.decoder); err != nil {
		t.Fatal(err)
	}
	run := &selfRegisteredRun{f: permission, d: d, ctx: ctx}
	run.k = a.keepSelfRegistered(ctx, d)
	agent1478Attach(t, run)
	a.keepAgentEnrollments(ctx, d)

	agent1478Register(t, run, catalogueAgentApplication, f.subject.Program)
	enrolled := agent1478Set(t, run, catalogueAgentApplication, "", true)
	keepQuestion := agent1478Question(t, run, catalogueAgentApplication)
	answer(t, permission, keepQuestion.ID, "keep")
	agent1478Wait(t, run, catalogueAgentApplication, "enrolled")
	local := t.TempDir()
	hostProgram := filepath.Join(local, "Programs", "Host", "Host.exe")
	if err := os.MkdirAll(filepath.Dir(hostProgram), 0o700); err != nil {
		t.Fatal(err)
	}
	// A kept host is always a signed program; its Allow pins no image.
	signed, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "explorer.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostProgram, signed, 0o600); err != nil {
		t.Fatal(err)
	}
	agent1478Register(t, run, catalogueHostParty, hostProgram)
	open := func(ctx context.Context, peer fileid.Peer, path string) (*oasetup.HeldApplicationManifest, error) {
		h, err := oasetup.OpenHeldApplicationImage(ctx, peer, path)
		if err == nil {
			h.Code, h.Proof = identity.Code{Subject: "Fixture Host Vendor", Trusted: true}, identity.ProofBound
		}
		return h, err
	}
	held, source, err := fixtureHostImage(ctx, hostProgram, open)
	if err != nil {
		t.Fatal(err)
	}
	_ = held.Close()
	ref, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	host := catalogueHostRecord{Reference: ref, Source: catalogueHostSource, Image: source}
	var captureAllowHold atomic.Bool
	var allowHostHold atomic.Pointer[oasetup.HeldApplicationManifest]
	type checkKeptPreparation struct{}
	d.catalogueHostHold = func(ctx context.Context, host catalogueHostRecord) (*oasetup.HeldApplicationManifest, error) {
		held, err := fixtureKeptHostImage(ctx, hostProgram, host, open)
		if err != nil {
			return nil, err
		}
		if check, ok := ctx.Value(checkKeptPreparation{}).(func(context.Context) error); ok {
			if err := check(ctx); err != nil {
				return nil, errors.Join(err, held.Close())
			}
		}
		if captureAllowHold.CompareAndSwap(true, false) {
			allowHostHold.Store(held)
		}
		return held, nil
	}
	d.mu.Lock()
	mark := d.unconfirmed[catalogueAgentApplication]
	d.mu.Unlock()
	if err := writeCatalogueCompanion(ctx, d.dir, catalogueEnrollmentCompanion{Version: 1, App: catalogueAgentApplication, Revision: enrolled.Revision, Question: keepQuestion.ID, Image: mark.ProgramKey, Host: host}, mark); err != nil {
		t.Fatal(err)
	}

	program := filepath.Join(t.TempDir(), "picture-fixture.exe")
	f.manifest.Name, f.manifest.Title = name, title
	f.manifest.Offers.Commands = []appmodel.DeclaredCommand{{Name: command, Class: appmodel.CommandClassEdit}}
	f.manifest.Requests = []registration.RequestedPermission{}
	if declared {
		f.manifest.Requests = []registration.RequestedPermission{{Action: "abstraction.facade/command.edit", Resource: `{"command":"` + command + `"}`, Purpose: "Change what is open."}}
	}
	f.description.Kinds = []appmodel.Kind{{Name: kind, Schema: `{}`, Fields: []appmodel.KindField{}}}
	f.description.Commands = []appmodel.CommandSpec{{Name: command, Title: "Edit", Class: appmodel.CommandClassEdit,
		InputSchema: `{"type":"object","properties":{"ops":{"type":"array","minItems":1,"maxItems":64,"items":{"type":"object"}}},"required":["ops"],"additionalProperties":false}`, OutputSchema: `{}`, Targets: []string{}}}
	if err := os.WriteFile(program, manifestPE(registration.EncodeManifest(f.manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	picture := &unsignedRun{selfRegisteredRun: run, program: program, subject: rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(program)}, name: name}
	picture.register(t)
	kept := picture.keep(t)
	if kept.KeepIdentity == "" || kept.KeepIdentity != kept.FileRevision {
		t.Fatalf("initial Keep did not retain an identity: %+v", kept)
	}
	bind := func(revision string) {
		f.s.bindMu.Lock()
		f.s.binding.application, f.s.binding.manifestRevision = name, revision
		f.s.bindMu.Unlock()
		lease.application = name
		// The fixture's presence lasts the test: its announced lease would
		// lapse in a test that runs past it under load.
		lease.deadline = testWaitDeadline(t)
		d.mu.Lock()
		d.instances[f.instance] = lease
		d.mu.Unlock()
	}
	bind(kept.Revision)
	f.g.load = f.g.loadDeclaration
	// drift moves the app's revision ahead of its command count, as an
	// edit the person makes in the app itself does.
	var drift atomic.Int32
	f.mu.Lock()
	f.answer = func(name string, _ json.RawMessage) []byte {
		if name == "app_contexts" {
			revision := "r" + strconv.Itoa(int(f.effects.Load()+drift.Load())+1)
			raw, _ := appmodel.ToJSON(&appmodel.ContextPage{Outcome: appmodel.ReadingOutcomePage, Contexts: []appmodel.ContextEntry{{Context: appmodel.ContextRef{Instance: f.instance, Context: "view", Epoch: "e1"}, Revision: revision}}})
			return raw
		}
		if name == command {
			revision := "r" + strconv.Itoa(int(f.effects.Add(1))+1)
			raw, _ := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: revision, Effects: `{}`})
			return raw
		}
		return nil
	}
	f.mu.Unlock()
	if err := a.rights.policy.Set(f.subject, "abstraction.facade/command.edit", "app:"+name, true); err != nil {
		t.Fatal(err)
	}
	questions, policy := graphEditTestOperators(t, a)
	caller := f.client(time.Until(testWaitDeadline(t)))
	call := appmodel.GatewayCall{Application: name, Instance: f.instance, Tool: command,
		Arguments: `{"ops":[{"op":"set_mode","node":"7","mode":"mute"}]}`, ExpectedRevision: "r1"}
	// started is the call the last start sent, at the revision it read.
	var started appmodel.GatewayCall
	start := func(n int) (string, <-chan applications.CallResult) {
		done, key := make(chan applications.CallResult, 1), receiptKey(n, time.Now())
		call := call
		call.ExpectedRevision = "r" + strconv.Itoa(int(f.effects.Load()+drift.Load())+1)
		started = call
		go func() {
			result, err := caller.Call(key, call)
			if err != nil {
				t.Error(err)
			}
			done <- result
		}()
		return key, done
	}
	question := func(done <-chan applications.CallResult) asks.Record {
		until := time.NewTimer(time.Until(testWaitDeadline(t)))
		defer until.Stop()
		for {
			if rows := pendingApplicationQuestions(t, permission); len(rows) == 1 {
				return rows[0]
			}
			select {
			case result := <-done:
				if result.Answer != nil && result.Answer.Result != nil {
					t.Fatalf("no question before result: %+v", *result.Answer.Result)
				}
				t.Fatalf("no question before result: %+v, answer %+v", result, result.Answer)
			case <-time.After(5 * time.Millisecond):
			case <-until.C:
				t.Fatal("no graph permission question")
			}
		}
	}
	requireApplied := func(result applications.CallResult) {
		t.Helper()
		if result.Answer != nil && result.Answer.Result != nil && result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied {
			t.Fatalf("native graph edit refused: %+v", *result.Answer.Result)
		}
		if result.Answer == nil || result.Answer.Result == nil || result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied {
			t.Fatalf("native graph edit failed: %+v, answer %+v", result, result.Answer)
		}
	}
	if !declared {
		// No request: the edit class's grant decides, with no question.
		_, done := start(902)
		requireApplied(<-done)
		if rows := pendingApplicationQuestions(t, permission); len(rows) != 0 || f.effects.Load() != 1 {
			t.Fatalf("an undeclared command took the kept-class path: %d questions, %d effects", len(rows), f.effects.Load())
		}
		return
	}
	onceKey, oncePending := start(903)
	onceQuestion := question(oncePending)
	if !slices.Equal(onceQuestion.Options, []string{"once", "allow", "refuse"}) {
		t.Fatalf("graph consent options: %v", onceQuestion.Options)
	}
	onceAnswer, err := grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, onceQuestion.ID, "once")
	if err != nil || onceAnswer.Decision.Outcome != askswire.OperatorDecisionOutcomeAnswered || onceAnswer.Edit != nil {
		t.Fatalf("Allow once wrote a rule or failed: %+v %v", onceAnswer, err)
	}
	requireApplied(<-oncePending)
	onceReplay, err := caller.Call(onceKey, call)
	if err != nil {
		t.Fatal(err)
	}
	requireApplied(onceReplay)
	if f.effects.Load() != 1 {
		t.Fatal("Allow once replay dispatched again")
	}
	// The app changes while the person decides: the allowed edit reads
	// stale and nothing reaches the app.
	_, drifting := start(908)
	driftQuestion := question(drifting)
	drift.Store(1)
	if _, err := grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, driftQuestion.ID, "once"); err != nil {
		t.Fatal(err)
	}
	if result := <-drifting; result.Answer == nil || result.Answer.Result == nil ||
		result.Answer.Result.Outcome != appmodel.CommandOutcomeStale || result.Answer.Result.Reason != "revision" || f.effects.Load() != 1 {
		t.Fatalf("an edit allowed at a changed app: %+v, %d effects", result, f.effects.Load())
	}
	drift.Store(0)
	key, pending := start(904)
	request := question(pending)
	if request.TypedPermission == nil || request.TypedPermission.Effect.Subject.Program != host.Image.Program {
		t.Fatalf("question is not for the proved host: %+v", request)
	}
	effect := request.TypedPermission.Effect
	target, ok := grants.KeptGraphEditTarget(effect)
	if !ok || target.Keep != kept.KeepIdentity || target.Enrollment != enrolled.Revision || target.Application != name || target.Command != command || target.Class != "edit" {
		t.Fatalf("wrong permission scope: %+v", target)
	}
	peer, _ := applicationV3NativePeer(t)
	intent := askswire.PermissionIntent{RequestKey: "app-direct-request", Selection: &effect.Selections[0]}
	if result, err := a.preparePermission(ctx, peer, intent); err != nil || result.Outcome == askswire.PermissionOutcomePending {
		t.Fatalf("direct Asks request was admitted: %+v %v", result, err)
	}
	if checkPreSave {
		probe, outcome, err := a.book.AskTypedPermissionWithOnceAuthorizedFrom(a.scope, "runtime", "kept-before-save", *request.TypedPermission, listen.Seen{}, asks.Publisher{}, func() error { return nil })
		if err != nil || outcome != "pending" {
			t.Fatalf("prepare kept Allow fixture: %s %v", outcome, err)
		}
		if _, outcome, err := a.book.AnswerTypedPermissionIfPendingAuthorized(probe.ID, "allow", func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
			t.Fatalf("answer kept Allow fixture: %s %v", outcome, err)
		}
		var unlockBook func()
		defer func() {
			if unlockBook != nil {
				unlockBook()
			}
		}()
		requireNotAttempted := func(caller context.Context, want error, check func(context.Context) error) {
			t.Helper()
			call := context.WithValue(caller, checkKeptPreparation{}, check)
			_, release, err := a.savePermissionEffect(call, permission.panel, permission.revision(t), probe.ID, func() error {
				t.Error("an unprepared or unpinned kept Allow reached the edit")
				return errors.New("test: unexpected edit")
			}, false)
			if unlockBook != nil {
				unlockBook()
				unlockBook = nil
			}
			if !errors.Is(err, want) || release {
				t.Fatalf("kept Allow before save: release=%v error=%v want %v", release, err, want)
			}
			row, found, err := a.book.ApplicationRecord(probe.ID)
			if err != nil || !found || row.Option != "allow" {
				t.Fatalf("retained Allow readback: found=%v option=%q error=%v", found, row.Option, err)
			}
			if saved, err := a.rights.policy.AppliedPermissionEffect(probe.ID); err != nil || saved {
				t.Fatalf("unattempted edit receipt: saved=%v error=%v", saved, err)
			}
		}
		refused := errors.New("test: kept host preparation refused")
		// The kept hold runs in the save's context. With an answering call
		// that has no deadline, the save adds none of its own.
		requireNotAttempted(ctx, refused, func(save context.Context) error {
			if _, ok := save.Deadline(); ok {
				return errors.New("test: the save set a deadline of its own")
			}
			return refused
		})
		// Preparation still completes. Only the second Book pin meets the
		// lock, and the answering caller's deadline makes it return without
		// an edit. The save sets no deadline of its own.
		caller := &lockedSaveCaller{Context: ctx, deadline: testWaitDeadline(t), passed: make(chan struct{})}
		defer caller.pass()
		locked := false
		requireNotAttempted(caller, context.DeadlineExceeded, func(ctx context.Context) error {
			var err error
			unlockBook, err = cas.LockContext(ctx, permission.bookPath, false)
			locked = err == nil
			caller.pass()
			return err
		})
		if !locked {
			t.Fatal("the fixture did not acquire the second pin's Book lock")
		}
	}
	// The Allow verifies the requester's image in full, with an unchanged
	// file and a fresh cached verdict for it.
	read := d.agentImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var requesterReads atomic.Int64
	d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		if identity.SameSubjectProgram(program, mark.Program) {
			requesterReads.Add(1)
		}
		return read(ctx, program, binding)
	}
	if _, err := d.admittedAgentImage(ctx, mark.Program, mark.Agent.Binding); err != nil {
		t.Fatal(err)
	}
	cached := requesterReads.Load()
	var reports atomic.Int32
	removeReport := sync.OnceFunc(a.rights.policy.OnChangeChecked(func() error {
		reports.Add(1)
		// The waiting command may independently hold this image. Read the
		// specific handle prepared by the operator's Allow.
		if held := allowHostHold.Load(); held == nil || held.File != nil {
			return errors.New("kept Allow report did not see its prepared hold released")
		}
		check, cancel := context.WithCancel(ctx)
		defer cancel()
		found, err := a.book.WithApplicationRecordContext(check, request.ID, func(record asks.Record, scope string, _ []string) error {
			if scope != a.scope || record.Option != "allow" || record.TypedPermission == nil || record.TypedPermission.Digest != request.TypedPermission.Digest {
				return errors.New("kept Allow report did not find the saved answer")
			}
			return nil
		})
		if err != nil || !found {
			return errors.Join(errors.New("kept Allow report could not retake the Book pin"), err)
		}
		if !d.lock(check) {
			return errors.New("kept Allow report could not retake the directory lock")
		}
		d.mu.Unlock()
		unlock, err := cas.LockContext(check, a.rights.path, false)
		if err != nil {
			return errors.Join(errors.New("kept Allow report could not retake the Rights CAS lock"), err)
		}
		unlock()
		saved, err := a.rights.policy.AppliedPermissionEffect(request.ID)
		if err != nil || !saved {
			return errors.Join(errors.New("kept Allow report did not find its Rights receipt"), err)
		}
		return nil
	}))
	defer removeReport()
	captureAllowHold.Store(true)
	allow, err := grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, request.ID, "allow")
	removeReport()
	if err != nil || allow.Edit == nil || allow.Edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatalf("save graph Allow: %+v %v", allow, err)
	}
	if reports.Load() != 1 {
		t.Fatalf("expected one completed Allow report before the reply, got %d", reports.Load())
	}
	if requesterReads.Load() == cached {
		t.Fatal("graph Allow trusted the cached requester image verdict")
	}
	requireApplied(<-pending)
	replay, err := caller.Call(key, started)
	if err != nil {
		t.Fatal(err)
	}
	requireApplied(replay)
	if f.effects.Load() != 2 {
		t.Fatal("receipt replay dispatched again")
	}
	for _, class := range []string{"edit", "commit", "spend", "destroy"} {
		if got := a.rights.decide(ctx, effect.Subject, "abstraction.facade/command."+class, "app:"+name); got.Outcome == rights.DecisionOutcomePermitted {
			t.Fatalf("the lasting edit added a legacy %s grant: %+v", class, got)
		}
	}
	disabled := d.changeApplicationV3(ctx, permission.panel, name, kept.Revision, "disabled")
	enabled := d.changeApplicationV3(ctx, permission.panel, name, disabled.Revision, "enabled")
	if disabled.Outcome != legacy.ApplicationOutcomeApplied || enabled.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(disabled, enabled)
	}
	bind(enabled.Revision)
	_, next := start(905)
	requireApplied(<-next)
	if edited, err := grants.UndoPermissionQuestion(ctx, questions, policy, d.owner, request.ID); err != nil || edited.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatalf("revoke: %+v %v", edited, err)
	}
	_, revoked := start(906)
	again := question(revoked)
	if again.ID == request.ID || again.TypedPermission.Digest != request.TypedPermission.Digest {
		t.Fatalf("revocation did not ask afresh for the same scope: %+v", again)
	}
	if checkPreSave {
		var reports atomic.Int64
		removeFailure := a.rights.policy.OnChangeChecked(func() error { reports.Add(1); return reportFailure })
		allow, err = grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, again.ID, "allow")
		removeFailure()
		if err != nil || allow.Edit == nil || allow.Edit.Outcome != rights.PolicyEditOutcomeUnavailable || allow.NotSaved || reports.Load() != 1 {
			t.Fatalf("kept Allow with a failed report: %+v %v, reports %d", allow, err, reports.Load())
		}
		want := "asks: typed permission: permission Allow " + again.ID + ": outcome=" + rights.PolicyEditOutcomeApplied.String() + ": " + reportFailure.Error()
		if got := diagnostic.Load(); got == nil {
			t.Fatal("an applied kept Allow with a failed report produced no diagnostic")
		} else if *got != want {
			t.Fatalf("kept Allow diagnostic = %q, want %q", *got, want)
		}
		if saved, err := a.rights.policy.AppliedPermissionEffect(again.ID); err != nil || !saved {
			t.Fatal("the report failure changed the kept Allow receipt", saved, err)
		}
		if record, found, err := a.book.ApplicationRecord(again.ID); err != nil || !found || record.Option != "allow" {
			t.Fatal("the report failure changed the recorded kept Allow", record, found, err)
		}
	} else {
		allow, err = grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, again.ID, "allow")
		if err != nil || allow.Edit == nil || allow.Edit.Outcome != rights.PolicyEditOutcomeApplied {
			t.Fatalf("save new Allow after revocation: %+v %v", allow, err)
		}
	}
	requireApplied(<-revoked)
	if out := d.changeApplicationV3(ctx, permission.panel, name, enabled.Revision, "remove"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	picture.register(t)
	replacement := picture.keep(t)
	if replacement.KeepIdentity == kept.KeepIdentity {
		t.Fatal("replacement inherited the removed Keep")
	}
	bind(replacement.Revision)
	_, rebound := start(907)
	fresh := question(rebound)
	newTarget, ok := grants.KeptGraphEditTarget(fresh.TypedPermission.Effect)
	if !ok || newTarget.Keep != replacement.KeepIdentity || fresh.TypedPermission.Digest == request.TypedPermission.Digest {
		t.Fatalf("replacement did not ask for a new Keep scope: %+v", fresh)
	}
	if _, err := grants.AnswerPermissionQuestion(ctx, questions, policy, d.owner, fresh.ID, "refuse"); err != nil {
		t.Fatal(err)
	}
	<-rebound
	if f.effects.Load() != 4 {
		t.Fatalf("replacement inherited a previous Allow: %d", f.effects.Load())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]int{}
	for _, record := range f.records {
		// A replay names no context; it repeats the record of the call it replays.
		if record.Command == command && record.Outcome == "applied" && record.Context != nil && record.RevisionAfter != record.RevisionBefore {
			seen[record.RevisionAfter]++
		}
	}
	if len(seen) != 4 || seen["r2"] != 1 || seen["r3"] != 1 || seen["r4"] != 1 || seen["r5"] != 1 {
		t.Fatalf("activity revisions: %v, records: %+v", seen, f.records)
	}
}

func graphEditTestOperators(t *testing.T, a *runtimeAsks) (*askclient.PermissionOperator, *rightsclient.SelectorOperator) {
	t.Helper()
	endpoint := testPipe("kept-graph-edit", "asks")
	h, err := asksservice.Listen(endpoint, a.book)
	if err != nil {
		t.Fatal(err)
	}
	operator := func(context.Context, *identity.Peer) error { return nil }
	if err := h.EnableOperator(operator); err != nil {
		t.Fatal(err)
	}
	policyEndpoint := testPipe("kept-graph-edit", "rights")
	r, err := rightsservice.Listen(policyEndpoint, a.rights.policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.EnableOperator(operator); err != nil {
		t.Fatal(err)
	}
	if err := r.EnablePermissionEffects(a.applyPermissionAllow, a.undoPermissionEffect); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- h.Serve(t.Context()) }()
	go func() { done <- r.Serve(t.Context()) }()
	t.Cleanup(func() {
		h.Close()
		r.Close()
		for range 2 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	return askclient.NewPermissionOperatorWithTransport(listen.FrameClient{Endpoint: endpoint}), rightsclient.NewSelectorOperatorWithTransport(listen.FrameClient{Endpoint: policyEndpoint})
}

// fixtureHostImage holds a fixture host image and names it as a kept host
// record does.
func fixtureHostImage(ctx context.Context, program string, open func(context.Context, fileid.Peer, string) (*oasetup.HeldApplicationManifest, error)) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	held, err := open(ctx, fileid.Self, program)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	return held, applicationV3Source{Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)), FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}, nil
}

// fixtureKeptHostImage reopens the kept fixture host image unchanged.
func fixtureKeptHostImage(ctx context.Context, program string, record catalogueHostRecord, open func(context.Context, fileid.Peer, string) (*oasetup.HeldApplicationManifest, error)) (*oasetup.HeldApplicationManifest, error) {
	held, image, err := fixtureHostImage(ctx, program, open)
	if err != nil {
		return nil, err
	}
	if image != record.Image {
		return nil, errors.Join(errors.New("fixture host image changed"), held.Close())
	}
	return held, nil
}
