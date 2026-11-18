package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// boxOwnApplication is the box application the fixture runtime configures.
const boxOwnApplication = "opencode"

func TestPermissionsShowConfiguredSandboxOwnChats(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the runtime compiles boxed OpenCode policy on Windows")
	}
	own(t)
	var allow atomic.Bool
	var proofCalls atomic.Int32
	panelDefaultsRuntime(t, &allow, func(policy *rights.DecisionPolicy) {
		if err := policy.ConfigureBoxOwn([]rights.BoxOwn{{App: boxOwnApplication, Proved: func(context.Context, rwire.Subject) bool {
			proofCalls.Add(1)
			return false
		}}}); err != nil {
			t.Fatal(err)
		}
	})
	door := &boxOwnPanelFixture{
		box: applications.ApplicationBox{Outcome: applications.OutcomePage, Application: boxOwnApplication, Boxed: true, Source: applications.BoxSourceDeclaration},
	}
	bound := applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: door})
	useAppBoxDoor(t, bound)
	registry := &boxOwnRegistryFixture{page: applications.Page{Outcome: applications.OutcomePage, Cursor: "fixture-epoch.snapshot.1"}}
	self, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	oldTransport := boxOwnApplicationTransport
	t.Cleanup(func() { boxOwnApplicationTransport = oldTransport })
	boxOwnApplicationTransport = func(_ context.Context, _ *facade.Machine, process identity.Process) (applications.ApplicationsTransport, error) {
		if process.PID != self.PID || !process.StartTime.Equal(self.StartTime) {
			return nil, errors.New("the Permissions request did not retain the Rights process occurrence")
		}
		return boxOwnApplicationFixtureTransport{
			directory: &applications.ApplicationsDispatcher{Handler: registry},
			operator:  &applications.ApplicationsOperatorDispatcher{Handler: door},
		}, nil
	}
	kept := boxOwnTestRegistration(boxOwnApplication)
	registry.page.Registrations = []registration.Registration{kept}
	h := (&servicePanel{}).handler("test-key")
	read := func(t *testing.T, want bool, outcome string) {
		t.Helper()
		r := panelRequest(t, h, "/rights/defaults", nil)
		view := decodePanel[defaultsView](t, r.Code, r.Body.Bytes())
		label := ""
		if want {
			label = "In its sandbox, OpenCode may keep its own chats."
		}
		if view.Outcome != outcome || view.BoxOwn != want || view.BoxOwnLabel != label {
			t.Fatalf("configured box read = %+v, want %s/%v", view, outcome, want)
		}
		if strings.Contains(r.Body.String(), "PRIVATE") || r.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("the read must omit native paths and avoid caching")
		}
		if outcome == "page" && (len(view.Defaults) == 0 || view.Agents == nil) {
			t.Fatal("the compiled policy read displaced the account defaults")
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/rights/defaults", nil)
	request.Host = "127.0.0.1:8734"
	unkeyed := httptest.NewRecorder()
	h.ServeHTTP(unkeyed, request)
	if unkeyed.Code != http.StatusForbidden {
		t.Fatalf("an unkeyed Permissions read answered %d", unkeyed.Code)
	}
	read(t, false, "forbidden")
	if door.reads != 0 || registry.reads != 0 {
		t.Fatal("an unadmitted viewer read the box or registration")
	}
	allow.Store(true)
	read(t, true, "page") // The fixture has zero workspaces and zero instances.
	if registry.reads != 2 || door.reads != 1 {
		t.Fatal("the boxed row requires Observe, ReadBox, then the opaque snapshot recheck")
	}
	disabled, pending := kept, kept
	disabled.State = registration.StateDisabled
	pending.State = registration.StatePendingApproval
	sibling := boxOwnTestRegistration("sibling-app")
	mixed := kept
	mixed.Spec.Applications = []registration.ApplicationFacet{kept.Spec.Applications[0], sibling.Spec.Applications[0]}
	mixed.Applications = []registration.ApplicationReading{kept.Applications[0], sibling.Applications[0]}

	for _, tt := range []struct {
		name string
		rows []registration.Registration
	}{
		{"absent", nil},
		{"foreign", []registration.Registration{boxOwnTestRegistration("another-app")}},
		{"disabled", []registration.Registration{disabled}},
		{"pending", []registration.Registration{pending}},
		{"enabled program with ambiguous OpenCode facet", []registration.Registration{mixed}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry.page.Registrations = tt.rows
			before := door.reads
			read(t, false, "page")
			if door.reads != before {
				t.Fatal("uncertain registration reached ReadBox")
			}
		})
	}
	registry.page.Registrations = []registration.Registration{kept}
	for _, cursor := range []string{"fixture-epoch.changed.1", "new-runtime.snapshot.1"} {
		t.Run(cursor, func(t *testing.T) {
			start := registry.page.Cursor
			door.onRead = func() { registry.page.Cursor = cursor }
			t.Cleanup(func() { door.onRead, registry.page.Cursor = nil, start })
			read(t, false, "page")
		})
	}
	registry.next = &kept
	read(t, false, "page")
	registry.next = nil
	read(t, true, "page")

	boxed := false
	edit := panelRequest(t, h, "/app/opencode/box", appActionBody{Confirm: true, Boxed: &boxed})
	if result := decodePanel[appActionReply](t, edit.Code, edit.Body.Bytes()); result.Outcome != "applied" {
		t.Fatalf("unbox through app route: %+v", result)
	}
	read(t, false, "page")
	door.box.Boxed = true
	door.box.Application = "another-app"
	read(t, false, "page")
	door.box.Application, door.box.Source = boxOwnApplication, applications.BoxSourceNone
	read(t, false, "page")
	door.box = applications.ApplicationBox{Outcome: applications.OutcomeUnavailable, Source: applications.BoxSourceNone, Reason: "busy"}
	read(t, false, "page")
	if proofCalls.Load() != 0 {
		t.Fatal("Permissions called the live decision proof")
	}

	row := `<div id="rights-box-own" data-runtime-echo class="oa-group" hidden><div class="oa-row"><div class="oa-row-text">` +
		`<span class="oa-row-label" id="rights-box-own-label"></span><span class="oa-row-caption">A Block takes precedence.</span></div>` +
		`<div class="oa-row-control"></div></div></div>`
	if !strings.Contains(rightsPage, row) {
		t.Fatal("Permissions is missing the configured sandbox row with no controls")
	}
}

func TestPermissionsBoxOwnNeedsTheExactRuntimePolicy(t *testing.T) {
	own(t)
	oldTransport := boxOwnApplicationTransport
	t.Cleanup(func() { boxOwnApplicationTransport = oldTransport })
	var reads int
	boxOwnApplicationTransport = func(context.Context, *facade.Machine, identity.Process) (applications.ApplicationsTransport, error) {
		reads++
		return nil, errors.New("fixture must refuse policy before reading Applications")
	}
	exact := rwire.CompiledDefault{Name: "box-own", Action: grants.ApplicationMessageRetainAction, Resource: "app:opencode"}
	otherApp := rwire.CompiledDefault{Name: "box-own", Action: grants.ApplicationMessageRetainAction, Resource: "app:another-app"}
	notApp := rwire.CompiledDefault{Name: "box-own", Action: grants.ApplicationMessageRetainAction, Resource: "secret:opencode"}
	invalidApp := rwire.CompiledDefault{Name: "box-own", Action: grants.ApplicationMessageRetainAction, Resource: "app:Not An App"}
	otherAction := rwire.CompiledDefault{Name: "box-own", Action: "abstraction.facade/application.message", Resource: "app:opencode"}
	page := func(defaults ...rwire.CompiledDefault) rwire.CompiledDefaultPage {
		return rwire.CompiledDefaultPage{Outcome: rwire.PolicyPageOutcomePage, Defaults: defaults}
	}
	cases := []struct {
		name string
		page rwire.CompiledDefaultPage
		err  error
	}{
		{name: "older runtime", err: &rwire.ServiceError{Code: rwire.ServiceErrorCodeUnknownMethod}},
		{name: "refused", page: rwire.CompiledDefaultPage{Outcome: rwire.PolicyPageOutcomeForbidden}},
		{name: "resource other than an app", page: page(notApp)},
		{name: "invalid app", page: page(invalidApp)},
		{name: "different action", page: page(otherAction)},
		{name: "repeated exact policy", page: page(exact, exact)},
		{name: "conflicting action before exact policy", page: page(otherAction, exact)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := reads
			process := identity.Process{PID: 1, StartTime: time.Unix(1, 0)}
			if configuredBoxOwnPermission(t.Context(), nil, boxOwnPolicyFixture{tc.page, tc.err}, process) != "" || reads != before {
				t.Fatal("Permissions advanced past an unsupported compiled policy")
			}
		})
	}
	// The policy names its app: another configured app's registration is read.
	process := identity.Process{PID: 1, StartTime: time.Unix(1, 0)}
	if configuredBoxOwnPermission(t.Context(), nil, boxOwnPolicyFixture{page: page(otherApp)}, process) != "" || reads != 1 {
		t.Fatal("Permissions did not follow the app the compiled policy names")
	}	// A list names each app once, and each listed app's registration is read
	// (RULING-2026-12-05-batch-2 7(c)).
	if configuredBoxOwnPermission(t.Context(), nil, boxOwnPolicyFixture{page: page(exact, otherApp)}, process) != "" || reads != 3 {
		t.Fatal("Permissions did not follow every app the compiled policy lists")
	}
}

func TestPermissionsBoxOwnRejectsMixedProgramFacet(t *testing.T) {
	kept := boxOwnTestRegistration(boxOwnApplication)
	for _, other := range []struct {
		name string
		add  func(*registration.RegistrationSpec)
	}{
		{"provider", func(spec *registration.RegistrationSpec) {
			spec.Providers = []registration.ProviderFacet{{Name: "sibling"}}
		}},
		{"server", func(spec *registration.RegistrationSpec) {
			spec.Servers = []registration.ServerFacet{{Name: "sibling"}}
		}},
		{"remote", func(spec *registration.RegistrationSpec) {
			spec.Remotes = []registration.RemoteFacet{{Name: "sibling"}}
		}},
	} {
		t.Run(other.name, func(t *testing.T) {
			mixed := kept
			other.add(&mixed.Spec)
			if _, enabled := explicitEnabledBoxOwnApp(&mixed, boxOwnApplication); enabled {
				t.Fatal("an enabled sibling does not establish the OpenCode facet's state")
			}
		})
	}
}

func TestPermissionsBoxOwnPinsResolvedRightsProcess(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the installed box policy uses Windows process proof")
	}
	own(t)
	var allow atomic.Bool
	allow.Store(true)
	panelDefaultsRuntime(t, &allow)
	ctx := t.Context()
	binding, err := panelMachine().ResolveService(ctx, facade.RightsOperatorContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	transport := binding.Transport()
	pinned, err := pinBoxOwnRightsProcess(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	self, err := identity.SelfProcess()
	if err != nil || pinned.Server.Process == nil || pinned.Server.Process.PID != self.PID ||
		!pinned.Server.Process.StartTime.Equal(self.StartTime) || transport.Server.Process != nil {
		t.Fatalf("pinned Rights process %+v, self %+v: %v", pinned.Server.Process, self, err)
	}
	operator := rightsclient.NewOperatorWithTransport(pinned)
	if page, err := operator.ListDefaultsContext(ctx); err != nil || page.Outcome != rwire.PolicyPageOutcomePage {
		t.Fatalf("normal Rights read with the exact process pin: %+v %v", page, err)
	}
	wrong := self
	wrong.StartTime = wrong.StartTime.Add(time.Second)
	pinned.Server.Process = &wrong
	if _, err := pinBoxOwnRightsProcess(ctx, pinned); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("the probe replaced a preexisting process expectation: %v", err)
	}
	if _, err := rightsclient.NewOperatorWithTransport(pinned).ListDefaultsContext(ctx); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("the normal read ignored a different process birth: %v", err)
	}
	transport.Server = nil
	if _, err := pinBoxOwnRightsProcess(ctx, transport); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("the probe accepted an endpoint without independent server trust: %v", err)
	}
}

type boxOwnApplicationFixtureTransport struct {
	directory *applications.ApplicationsDispatcher
	operator  *applications.ApplicationsOperatorDispatcher
}

func (f boxOwnApplicationFixtureTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	contract, _, err := fwire.ServiceMethod(frame)
	if err != nil {
		return nil, err
	}
	if contract == f.operator.ServiceContract() {
		return f.operator.ExchangeFrame(frame)
	}
	return f.directory.ExchangeFrame(frame)
}

type boxOwnPolicyFixture struct {
	page rwire.CompiledDefaultPage
	err  error
}

func (f boxOwnPolicyFixture) ListCompiledDefaultsContext(context.Context) (rwire.CompiledDefaultPage, error) {
	return f.page, f.err
}

type boxOwnPanelFixture struct {
	applications.ApplicationsOperator
	box    applications.ApplicationBox
	reads  int
	onRead func()
}

func (f *boxOwnPanelFixture) ReadBox(app string) (applications.ApplicationBox, error) {
	f.reads++
	if app != boxOwnApplication {
		return applications.ApplicationBox{Outcome: applications.OutcomeInvalid}, nil
	}
	if f.onRead != nil {
		f.onRead()
	}
	return f.box, nil
}

func (f *boxOwnPanelFixture) SetBox(app string, boxed bool) (applications.ApplicationBox, error) {
	if app != boxOwnApplication {
		return applications.ApplicationBox{Outcome: applications.OutcomeInvalid}, nil
	}
	f.box.Boxed, f.box.Source = boxed, applications.BoxSourcePerson
	out := f.box
	out.Outcome = applications.OutcomeApplied
	return out, nil
}

type boxOwnRegistryFixture struct {
	applications.Applications
	page  applications.Page
	reads int
	next  *registration.Registration
}

func (f *boxOwnRegistryFixture) Observe(q applications.Query) (applications.Page, error) {
	f.reads++
	if q.Application != boxOwnApplication || q.Limit != 1 || q.WaitMs != 0 {
		return applications.Page{Outcome: applications.OutcomeInvalid}, nil
	}
	if q.Cursor == "" {
		return f.page, nil
	}
	if q.Cursor != f.page.Cursor {
		return applications.Page{Outcome: applications.OutcomeStale}, nil
	}
	if f.next != nil {
		return applications.Page{Outcome: applications.OutcomePage, Cursor: "fixture-epoch.snapshot.2", Registrations: []registration.Registration{*f.next}}, nil
	}
	return applications.Page{Outcome: applications.OutcomePage, Cursor: q.Cursor}, nil
}

func boxOwnTestRegistration(app string) registration.Registration {
	manifest := registration.Manifest{Version: "applications@3", Name: app, Title: "OpenCode",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}}
	return nativeRegistrationFixture(manifest, `C:\PRIVATE\opencode.exe`, "r1", strings.Repeat("a", 64), nil)
}
