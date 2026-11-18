package main

import (
	asksresponderwait "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-asks/go/typedpermission"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

const typedTestProfile = "example.resources/named@1"
const typedTestAction = "example.resources/read"

func applicationPermissionRuntime(t *testing.T) *answererFixture {
	t.Helper()
	f := newAnswererFixture(t)
	configureApplicationPermissionRuntime(t, f)
	return f
}

func configureApplicationPermissionRuntime(t *testing.T, f *answererFixture) {
	t.Helper()
	var definitions []rwire.PermissionDefinition
	for _, definition := range grants.PermissionDefinitions() {
		if definition.ResourceProfile == rights.LegacyExactResourceProfile {
			definitions = append(definitions, definition)
		}
	}
	catalog, err := rights.NewDefinitionCatalog(definitions, map[string]func(string) bool{rights.LegacyExactResourceProfile: func(resource string) bool { return rights.ValidDecisionQuery("example/use", resource) }})
	if err != nil {
		t.Fatal(err)
	}
	f.a.rights.policy.Definitions = catalog
	for _, class := range []string{"read", "reveal", "propose", "edit", "commit", "spend", "destroy", "send"} {
		action, _ := grants.ApplicationCommandAction(class, "app:editor")
		if err := f.a.rights.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuntimeDelegatedTypedPermissionsAreForbiddenBeforeAnyEffect(t *testing.T) {
	f := applicationPermissionRuntime(t)
	p, err := grants.ApplicationPermission(f.comfy, "app:editor", "Editor", "read")
	if err != nil {
		t.Fatal(err)
	}
	r, outcome, err := f.a.book.AskTypedPermissionOccurrenceAuthorizedFrom(f.a.scope, "runtime", "routine-1", p, listen.Seen{}, asks.Publisher{}, func() error { return nil })
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	f.enroll(t, f.answerer)
	check := func(option string) {
		t.Helper()
		if f.answerable(f.me(), r, option) {
			t.Fatal("typed permission offered to an enrolled responder", option)
		}
		_, _, err := f.a.book.AnswerTypedPermissionAsResponderAuthorized(r.ID, option, f.answerer.Program, func(record asks.Record, scope string) error {
			effect, err := f.a.authorizeAnswerer(t.Context(), f.me(), record, scope, option)
			if effect != nil {
				t.Error("permission authorization returned an effect", option)
			}
			return err
		})
		if !errors.Is(err, asks.ErrAnswererForbidden) {
			t.Fatal("typed permission answer", option, err)
		}
	}
	before := f.revision(t)
	check("allow")
	check("refuse")
	if pending, ok, err := f.a.book.ApplicationRecord(r.ID); err != nil || !ok || !pending.Pending() {
		t.Fatal("delegated attempt changed the person's question", pending, ok, err)
	}
	// The retained responder attribution is an inert historical fixture.
	// It carries no target rule or historical permission effect.
	if _, outcome, err := f.a.book.AnswerTypedPermissionAsResponderAuthorized(r.ID, "allow", f.answerer.Program, func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	check("allow")
	check("refuse")
	if f.revision(t) != before {
		t.Fatal("a typed answer or its replay changed Rights")
	}
	edit, err := f.a.applyPermissionAllow(t.Context(), f.panel, before, r.ID, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeInvalid || f.revision(t) != before {
		t.Fatal("operator retry changed the historical delegated answer", edit, err)
	}
}

func TestRuntimeResponderWaitOmitsLivePermissionRequests(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("fixture uses native Program IPC; no XPC proof")
	}
	f := applicationPermissionRuntime(t)
	program := copyTestBinary(t, "oa-responder-preview")
	respondingProgram := rwire.Subject{Account: f.answerer.Account, Program: program}
	if edit := f.enroll(t, respondingProgram); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("responder enrollment", edit)
	}
	p, err := grants.ApplicationPermission(f.comfy, "app:editor", "Editor", "read")
	if err != nil {
		t.Fatal(err)
	}
	typed, outcome, err := f.a.book.AskTypedPermissionOccurrenceAuthorizedFrom(f.a.scope, "runtime", "live-permission", p, listen.Seen{}, asks.Publisher{}, func() error { return nil })
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	first := f.ask(t, f.comfy, host.ModelLookupAction, "hf")
	for _, record := range []asks.Record{first, typed} {
		_, release := f.a.book.ObserveQuestionWait(record.ID)
		t.Cleanup(release)
		if f.a.book.LiveQuestionWaiters(record.ID) != 1 {
			t.Fatal("permission wait fixture is absent", record.ID)
		}
	}
	f.a.endpoint = listen.Endpoint(fmt.Sprintf("preview-permission-responder-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	var options host.Options
	f.a.configure(&options)
	h, err := asksservice.Listen(options.QuestionEndpoint, options.QuestionBook)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	for _, configure := range []func() error{
		func() error { return h.EnableResponderPreparation(f.a.rights.policy.PrepareMetaHolderContext) },
		func() error { return h.EnableResponderAdmission(options.QuestionResponderAdmission) },
		func() error { return h.EnableResponder(options.QuestionResponder) },
		func() error { return h.EnableResponderWait(options.QuestionResponderWait) },
	} {
		if err := configure(); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = h.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	before := f.revision(t)
	var view permissionWaitFixtureView
	if err := json.Unmarshal(runHelper(t, program, runtimeFlags{endpoint: options.QuestionEndpoint}, "permission-wait", typed.ID), &view); err != nil {
		t.Fatal(err)
	}
	if page := view.Waiting; page.Outcome != asksresponderwait.OutcomePage || len(page.IDs) != 0 || !page.Complete {
		t.Fatal("permission questions appeared in responder-wait", page)
	}
	for _, answer := range view.Answers {
		if answer.Outcome != askswire.OperatorDecisionOutcomeForbidden || answer.Record != nil || answer.Effect != askswire.ResponderEffectOutcomeNone || answer.TargetOutcome != "" {
			t.Fatal("typed permission answer displayed or applied", answer)
		}
	}
	for _, record := range []asks.Record{first, typed} {
		if current, found, err := f.a.book.ApplicationRecord(record.ID); err != nil || !found || !current.Pending() {
			t.Fatal("permission question left the person", current, found, err)
		}
	}
	if f.revision(t) != before {
		t.Fatal("responding to a permission question changed Rights")
	}
}

type permissionWaitFixtureView struct {
	Waiting asksresponderwait.WaitingPage
	Answers [2]askswire.ResponderDecision
}

func readPermissionWaitFixture(ctx context.Context, transport listen.FrameClient, id string) (permissionWaitFixtureView, error) {
	var view permissionWaitFixtureView
	var err error
	view.Waiting, err = asksresponderwait.NewResponderWaitClient(transport.WithContext(ctx)).ListWaiting("", 16)
	if err != nil {
		return view, err
	}
	responder := askswire.NewQuestionResponderClient(transport.WithContext(ctx))
	for i, option := range []string{"allow", "refuse"} {
		view.Answers[i], err = responder.Answer(id, option)
		if err != nil {
			return view, err
		}
	}
	return view, nil
}

func TestRuntimeApplicationPermissionStandingPersonOnlyAndRetainedOperatorCompletion(t *testing.T) {
	f := applicationPermissionRuntime(t)
	f.enroll(t, f.answerer)
	p, err := grants.ApplicationPermission(f.comfy, "app:editor", "Editor", "edit")
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := f.a.book.AskTypedPermissionOccurrenceAuthorizedFrom(f.a.scope, "runtime", "standing-1", p, listen.Seen{}, asks.Publisher{}, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if f.answerable(f.me(), r, "allow") || f.answerable(f.me(), r, "refuse") {
		t.Fatal("standing effect offered to assistant")
	}
	if _, _, err := f.a.book.AnswerTypedPermissionIfPendingAuthorized(r.ID, "allow", func(asks.Record, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	edit, err := f.a.applyPermissionAllow(t.Context(), f.panel, f.revision(t), r.ID, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied || len(edit.Current) != 3 {
		t.Fatal(edit, err)
	}
	for _, s := range p.Effect.Selections {
		if got := f.decide(f.comfy, s.Permission.Action, "app:editor"); got != rwire.DecisionOutcomePermitted {
			t.Fatal(got)
		}
	}
}

func TestTypedAllowReportFailureKeepsTheSavedEffect(t *testing.T) {
	f := applicationPermissionRuntime(t)
	a := f.a
	p, err := grants.ApplicationPermission(f.comfy, "app:editor", "Editor", "edit")
	if err != nil {
		t.Fatal(err)
	}
	q, outcome, err := a.book.AskTypedPermissionOccurrenceAuthorizedFrom(a.scope, "runtime", "typed-allow-report", p, listen.Seen{}, asks.Publisher{}, func() error { return nil })
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	if _, outcome, err := a.book.AnswerTypedPermissionIfPendingAuthorized(q.ID, "allow", func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	reportFailure := errors.New("fixture checked typed Allow report failed")
	var reports, diagnostics atomic.Int64
	want := fmt.Sprintf("asks: typed permission: permission Allow %s: outcome=%s: %v", q.ID, rwire.PolicyEditOutcomeApplied, reportFailure)
	report := a.report
	a.report = func(err error) {
		if err.Error() == want {
			diagnostics.Add(1)
		} else if report != nil {
			report(err)
		}
	}
	remove := a.rights.policy.OnChangeChecked(func() error {
		reports.Add(1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		found, err := a.book.WithApplicationRecordContext(ctx, q.ID, func(record asks.Record, _ string, _ []string) error {
			if record.Option != "allow" {
				return errors.New("typed Allow report lost the retained answer")
			}
			return nil
		})
		if err != nil || !found {
			t.Errorf("typed Allow report could not take the released Book pin: found=%t err=%v", found, err)
		}
		return reportFailure
	})
	defer remove()
	edit, err := a.applyPermissionAllow(t.Context(), f.panel, f.revision(t), q.ID, func() error { return nil })
	if edit.Outcome != rwire.PolicyEditOutcomeApplied || !errors.Is(err, reportFailure) || reports.Load() != 1 || diagnostics.Load() != 1 {
		t.Fatal(edit, err, reports.Load(), diagnostics.Load())
	}
	if saved, err := a.rights.policy.AppliedFirstUseAllow(q.ID); err != nil || !saved {
		t.Fatal("the report failure changed the typed legacy receipt", saved, err)
	}
	if record, found, err := a.book.ApplicationRecord(q.ID); err != nil || !found || record.Option != "allow" {
		t.Fatal("the report failure released the retained Allow", record, found, err)
	}
	for _, selection := range p.Effect.Selections {
		if got := f.decide(f.comfy, selection.Permission.Action, "app:editor"); got != rwire.DecisionOutcomePermitted {
			t.Fatal("the report failure changed the granted effect", got)
		}
	}
}

func TestRuntimeApplicationPermissionNativeConsentLifecycle(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("fixture uses native Program IPC; no XPC proof")
	}
	for _, scenario := range []string{"allow", "reveal_allow", "propose_allow", "standing_allow", "refuse", "deadline", "caller_changed", "rights_unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			f := applicationPermissionRuntime(t)
			endpoint := testPipe("application-consent", "asks")
			h, err := asksservice.Listen(endpoint, f.a.book)
			if err != nil {
				t.Fatal(err)
			}
			type consentResult struct {
				outcome, reason string
				quiet           func(context.Context) error
			}
			result := make(chan consentResult, 1)
			changed := make(chan struct{})
			if err := h.EnableAnsweringRequest(func(ctx context.Context, peer *identity.Peer) rwire.Decision {
				budget := 3 * time.Second
				if scenario == "deadline" {
					budget = 150 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(ctx, budget)
				defer cancel()
				recheck := func(ctx context.Context) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					select {
					case <-changed:
						return errors.New("captured caller changed")
					default:
						return nil
					}
				}
				class := "read"
				switch scenario {
				case "reveal_allow":
					class = "reveal"
				case "propose_allow":
					class = "propose"
				case "standing_allow":
					class = "edit"
				}
				outcome, reason, quiet := f.a.applicationPermissionConsent(ctx, peer, "app:editor", "Editor", class, "complete-native-scope-key", false, recheck)
				result <- consentResult{outcome, reason, quiet}
				return rwire.Decision{Outcome: rwire.DecisionOutcomeNotGranted}
			}); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- h.Serve(t.Context()) }()
			t.Cleanup(func() {
				h.Close()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(3 * time.Second):
					t.Error("consent host did not join")
				}
			})
			called := make(chan error, 1)
			go func() {
				_, err := askswire.NewQuestionResponderClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)}.WithContext(t.Context())).RequestAnswering()
				called <- err
			}()
			var pending asks.Record
			until := testWait(t)
			for pending.ID == "" {
				entries, _, err := f.a.book.ApplicationHistoryScoped()
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if entry.Record.TypedPermission != nil && entry.Record.Pending() {
						pending = entry.Record
						break
					}
				}
				if pending.ID != "" {
					break
				}
				select {
				case <-until:
					t.Fatal("no native application question")
				case <-time.After(time.Millisecond):
				}
			}
			if len(pending.TypedPermission.Effect.Selections) != 3 {
				t.Fatal("incomplete native request", pending)
			}
			if scenario == "caller_changed" {
				close(changed)
			}
			if scenario == "rights_unavailable" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.panel.Program), "decisions.json"), []byte("broken policy"), 0o600); err != nil {
					t.Fatal(err)
				}
				// The policy learns of another writer's change from its
				// folder notification; the answer waits until the rights
				// service itself reads the store as unreadable.
				unreadable := testWait(t)
				for permissionDisposition(f.a.permissionDecision(t.Context(), pending.TypedPermission.Effect, ""), 3) != askswire.PermissionOutcomeUnavailable {
					select {
					case <-unreadable:
						t.Fatal("the rights service still reads the damaged policy")
					case <-time.After(time.Millisecond):
					}
				}
			}
			if scenario != "deadline" {
				option := "allow"
				if scenario == "refuse" || scenario == "rights_unavailable" {
					option = "refuse"
				}
				if _, _, err := f.a.book.AnswerTypedPermissionIfPendingAuthorized(pending.ID, option, func(asks.Record, string) error { return nil }); err != nil {
					t.Fatal(err)
				}
				if option == "allow" {
					edit, err := f.a.applyPermissionAllow(t.Context(), f.panel, f.revision(t), pending.ID, func() error { return nil })
					if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
						t.Fatal(edit, err)
					}
				}
			}
			var got consentResult
			select {
			case got = <-result:
			case <-time.After(4 * time.Second):
				t.Fatal("native consent did not settle")
			}
			want := "permitted"
			if scenario == "refuse" {
				want = "refused"
			}
			if scenario == "deadline" || scenario == "caller_changed" || scenario == "rights_unavailable" {
				want = "unavailable"
			}
			if got.outcome != want || (got.quiet != nil) != (want == "permitted") {
				t.Fatal(got.outcome, got.reason)
			}
			if err := <-called; err != nil {
				t.Fatal(err)
			}
			if got.quiet != nil {
				deny := false
				subject := pending.TypedPermission.Effect.Subject
				class := "read"
				switch scenario {
				case "reveal_allow":
					class = "reveal"
				case "propose_allow":
					class = "propose"
				case "standing_allow":
					class = "edit"
				}
				action, _ := grants.ApplicationCommandAction(class, "app:editor")
				if _, err := f.a.rights.policy.ChangeRule(f.revision(t), subject, action, "app:editor", rights.RuleEdit{Permit: &deny, By: f.panel, Exact: true}, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				if got.quiet(t.Context()) == nil {
					t.Fatal("quiet dispatch check ignored current deny")
				}
			}
		})
	}
}

func typedRuntime(t *testing.T) (*runtimeAsks, rwire.Subject) {
	t.Helper()
	return typedRuntimeAt(t, filepath.Join(t.TempDir(), "rights.json"))
}

// typedRuntimeAt is typedRuntime over the rights file at rightsPath.
func typedRuntimeAt(t *testing.T, rightsPath string) (*runtimeAsks, rwire.Subject) {
	t.Helper()
	a, _ := firstUseBook(t)
	base, err := rights.NewDefinitionCatalog(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	definition := rwire.SelectorPermissionDefinition{Definition: rwire.PermissionDefinition{Action: typedTestAction, OwnerContract: "example.resources/reader@1", Operations: []string{"example.resources/reader@1#Read"}, ResourceProfile: typedTestProfile, ResourceType: "example.Target", EnforcedBy: []string{"example.resources/reader@1"}, Disclosure: "Returns raw values to this application", Lifecycle: "Account-owned name survives rotation", Served: true}, Label: "Read saved values", SupportedSelectors: []rwire.ResourceSelectorKind{rwire.ResourceSelectorKindOne, rwire.ResourceSelectorKindAll}, FirstUseSelectors: []rwire.ResourceSelectorKind{rwire.ResourceSelectorKindOne, rwire.ResourceSelectorKindAll}, Collection: "saved values in this account", AllEffect: "All present and future saved values", RequestType: "example.Target"}
	valid := func(b []byte) bool {
		v, e := rwire.DecodeRequest(b)
		return e == nil && v.Op == "named-target" && v.Name != "" && bytes.Equal(b, rwire.EncodeRequest(v))
	}
	catalog, err := base.WithSelectors([]rwire.SelectorPermissionDefinition{definition}, map[string]rights.ResourceProfile{typedTestProfile: {Prepare: func(b []byte) ([]byte, error) {
		if !valid(b) {
			return nil, errors.New("invalid owning target")
		}
		return slices.Clone(b), nil
	}, Validate: valid, Equal: bytes.Equal, AllowAll: true, Describe: func(b []byte) (string, error) {
		v, e := rwire.DecodeRequest(b)
		if e != nil {
			return "", e
		}
		return v.Name, nil
	}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(rightsPath, []string{typedTestAction}, catalog)
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	subject := rwire.Subject{Account: a.rights.owner, Program: identity.CanonicalProgramPath(program)}
	a.rights.policy, a.rights.typedFirstUse = policy, a.admitTypedService
	return a, subject
}
func typedTestSelection(all bool) rwire.PermissionSelection {
	s := rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: typedTestAction, ResourceProfile: typedTestProfile}, Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindAll}}
	if !all {
		s.Selector.Kind = rwire.ResourceSelectorKindOne
		s.Selector.Target = rwire.EncodeRequest(&rwire.Request{Op: "named-target", Name: "test saved value"})
	}
	return s
}

func TestRuntimeTypedPermissionNativeRequestAllowAtomicRetryUndo(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("fixture uses native non-XPC Program transport; no Mac proof claimed")
	}
	a, subject := typedRuntime(t)
	reportFailure := errors.New("fixture checked Undo report failed")
	var expectedUndoDiagnostic atomic.Pointer[string]
	var undoDiagnostics atomic.Int64
	report := a.report
	a.report = func(err error) {
		if want := expectedUndoDiagnostic.Load(); want != nil && err.Error() == *want && undoDiagnostics.Add(1) == 1 {
			return
		}
		report(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("runtime-typed-%d-%d", os.Getpid(), time.Now().UnixNano()))
	rightsHost, err := rightsservice.Listen(endpoint+"-rights", a.rights.policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = rightsHost.EnableOperator(func(context.Context, *identity.Peer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = rightsHost.EnablePermissionEffects(a.applyPermissionAllow, a.undoPermissionEffect); err != nil {
		t.Fatal(err)
	}
	rightsDone := make(chan error, 1)
	go func() { rightsDone <- rightsHost.Serve(context.Background()) }()
	t.Cleanup(func() {
		rightsHost.Close()
		select {
		case err := <-rightsDone:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Rights host did not drain")
		}
	})
	h, err := asksservice.Listen(endpoint, a.book)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.EnablePermission(a.preparePermission); err != nil {
		t.Fatal(err)
	}
	if err = h.EnablePermissionObservation(a.observePermission); err != nil {
		t.Fatal(err)
	}
	// The runtime saves the person's recorded Allow by itself. Its save stops
	// at the fence until the observer below waits, so the observer sees the
	// Allow before its rule and is woken by the commit.
	fenced, releaseSave := make(chan struct{}), make(chan struct{})
	var fenceOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSave) }) }
	defer release()
	a.flights.afterFence = func() {
		fenceOnce.Do(func() {
			close(fenced)
			select {
			case <-releaseSave:
			case <-t.Context().Done():
			}
		})
	}
	stopFollowing := a.followRights(t.Context())
	defer stopFollowing()
	if err = h.EnableOperator(func(context.Context, *identity.Peer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = h.EnableAskPolicy(func(context.Context, *identity.Peer, string) error { return errors.New("no ordinary asking grant") }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background()) }()
	t.Cleanup(func() {
		h.Close()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(2 * time.Second):
			t.Error("typed host did not drain")
		}
	})
	ctx := context.Background()
	app, operator := askswire.NewPermissionApplicationClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)}), askclient.NewPermissionOperatorWithTransport(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)})
	selection := typedTestSelection(true)
	intent := askswire.PermissionIntent{RequestKey: "typed-all", Selection: &selection, Purpose: "Read saved values"}
	observation, err := app.WithContext(ctx).Request(intent)
	if err != nil || observation.Outcome != askswire.PermissionOutcomePending || observation.Answer == nil {
		t.Fatalf("request %+v %v", observation, err)
	}
	id := observation.Answer.ID
	details, err := typedpermission.ReadPermissionDetailsContext(ctx, operator, subject.Account, id, typedPermissionValidators())
	if err != nil || details.Effect.Subject != subject || details.Display.Selections[0].AllEffect != "All present and future saved values" {
		t.Fatalf("details %+v %v", details, err)
	}
	if _, err = operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fenced:
	case <-testWait(t):
		t.Fatal("the runtime did not start saving the recorded Allow")
	}
	beforeCommit, err := app.WithContext(ctx).ObserveQuestion(id, 0)
	if err != nil || beforeCommit.Observation.Outcome != askswire.PermissionOutcomePending {
		t.Fatal("recorded Allow supplied authority", beforeCommit, err)
	}
	if saved, err := a.rights.policy.AppliedPermissionEffect(id); err != nil || saved {
		t.Fatal("recorded Allow supplied an early typed receipt", saved, err)
	}
	if saved, err := a.rights.policy.AppliedFirstUseAllow(id); err != nil || saved {
		t.Fatal("recorded Allow supplied an early legacy receipt", saved, err)
	}
	observed := make(chan askswire.PendingQuestion, 1)
	go func() {
		out, e := app.WithContext(ctx).ObserveQuestion(id, 1000)
		if e != nil {
			t.Error(e)
		}
		observed <- out
	}()
	waiting := time.NewTicker(time.Millisecond)
	for a.book.Gate().Waiting() == 0 {
		select {
		case out := <-observed:
			t.Fatal("permission observation returned without waiting", out)
		case <-waiting.C:
		case <-testWait(t):
			t.Fatal("permission observation did not wait")
		}
	}
	waiting.Stop()
	release()
	select {
	case out := <-observed:
		if out.Observation.Outcome != askswire.PermissionOutcomePermitted || out.Observation.PolicyRevision == "" {
			t.Fatal(out)
		}
	case <-testWait(t):
		t.Fatal("committed effect failed to wake permission observer")
	}
	// The Panel's Retry of the saved Allow reads applied.
	policyClient := rightsclient.NewSelectorOperatorWithTransport(listen.FrameClient{Endpoint: endpoint + "-rights", Server: fixtureServer(endpoint + "-rights")})
	result, err := grants.RetryPermissionEffect(ctx, operator, policyClient, subject.Account, id)
	if err != nil || result.Edit == nil || result.Edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("effect %+v %v", result, err)
	}
	current := a.rights.policy.CheckPermissionEffectContext(ctx, *details.Effect, "")
	if permissionDisposition(current, 1) != askswire.PermissionOutcomePermitted {
		t.Fatalf("retry not permitted: %+v", current)
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := policyClient.ApplyPermissionAllowContext(ctx, revision, id)
	// A replay of the applied Allow while it is in force reads applied and
	// writes nothing.
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied || edit.Revision != revision {
		t.Fatalf("receipt replay %+v %v", edit, err)
	}
	revision, _, _ = a.rights.policy.SelectorSnapshotContext(ctx)
	var reports atomic.Int64
	removeReport := a.rights.policy.OnChangeChecked(func() error {
		reports.Add(1)
		check, cancel := context.WithCancel(t.Context())
		defer cancel()
		found, err := a.book.WithApplicationRecordContext(check, id, func(record asks.Record, _ string, _ []string) error {
			if record.Option != "allow" {
				return errors.New("Undo report lost the retained answer")
			}
			return nil
		})
		if err != nil || !found {
			t.Errorf("Undo report could not take the released Book pin: found=%t err=%v", found, err)
		}
		return reportFailure
	})
	want := fmt.Sprintf("asks: typed permission: permission Undo %s: outcome=%s: %v", id, rwire.PolicyEditOutcomeApplied, reportFailure)
	expectedUndoDiagnostic.Store(&want)
	edit, err = policyClient.UndoPermissionEffectContext(ctx, revision, id)
	expectedUndoDiagnostic.Store(nil)
	removeReport()
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeUnavailable || reports.Load() != 1 {
		t.Fatalf("Undo with failed report: %+v %v reports=%d", edit, err, reports.Load())
	}
	if got := undoDiagnostics.Load(); got != 1 {
		t.Fatalf("expected one Undo diagnostic %q, got %d", want, got)
	}
	if record, found, err := a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatal("Undo report failure released the retained Allow", record, found, err)
	}
	if saved, err := a.rights.policy.AppliedPermissionEffect(id); err != nil || !saved {
		t.Fatal("Undo report failure changed the typed receipt", saved, err)
	}
	current = a.rights.policy.CheckPermissionEffectContext(ctx, *details.Effect, "")
	if permissionDisposition(current, 1) != askswire.PermissionOutcomePending {
		t.Fatalf("Undo left permission %+v", current)
	}
	afterUndo, err := app.WithContext(ctx).ObserveQuestion(id, 0)
	if err != nil || afterUndo.Observation.Outcome != askswire.PermissionOutcomePending {
		t.Fatal("old Allow survived Undo", afterUndo, err)
	}
	revision, _, _ = a.rights.policy.SelectorSnapshotContext(ctx)
	edit, err = policyClient.ApplyPermissionAllowContext(ctx, revision, id)
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeConflict || permissionDisposition(a.rights.policy.CheckPermissionEffectContext(ctx, *details.Effect, ""), 1) != askswire.PermissionOutcomePending {
		t.Fatalf("completed occurrence revived Undo: %+v %v", edit, err)
	}
	observation, err = app.WithContext(ctx).Request(intent)
	if err != nil || observation.Outcome != askswire.PermissionOutcomeAnswered || observation.Answer.ID != id {
		t.Fatalf("immutable request replay %+v %v", observation, err)
	}
}

func TestRuntimeTypedServiceAdmissionPreservesCapturedTarget(t *testing.T) {
	a, subject := typedRuntime(t)
	selection := typedTestSelection(false)
	operation := rwire.ConcreteResource{Permission: selection.Permission, Target: selection.Selector.Target}
	decision := a.rights.decideTypedAsking(context.Background(), subject, operation)
	if decision.Outcome != rwire.BatchCheckOutcomeChecked || decision.Outcomes[0] != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision %+v", decision)
	}
	records, _, err := a.book.ApplicationHistory()
	if err != nil || len(records) != 1 || records[0].TypedPermission == nil || records[0].TypedPermission.Origin != "service" || records[0].Publisher != "" || !bytes.Equal(records[0].TypedPermission.Effect.Selections[0].Selector.Target, operation.Target) {
		t.Fatalf("service admission %+v %v", records, err)
	}
	if _, _, err = a.book.AnswerTypedPermissionIfPendingAuthorized(records[0].ID, "refuse", func(asks.Record, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	a.rights.decideTypedAsking(context.Background(), subject, operation)
	records, _, err = a.book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatalf("refusal pacing %+v %v", records, err)
	}
}
