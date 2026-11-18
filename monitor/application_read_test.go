package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// applicationReadFake records the read rules the confirm handlers write.
type applicationReadFake struct {
	allowed []string
	err     error
}

func (f *applicationReadFake) allowPanelRead(_ context.Context, name string) error {
	f.allowed = append(f.allowed, name)
	return f.err
}

func TestAConfirmedRegistrationAllowsThePanelRead(t *testing.T) {
	apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
	p, h := applicationPanel(t, apps, manifestText(applicationTestProgram(t), "Example"))
	reads := p.appReadRules.(*applicationReadFake)
	row := pendingRows(t, h)[0]
	if len(reads.allowed) != 0 {
		t.Fatalf("showing the row wrote a rule: %v", reads.allowed)
	}
	if rec := connectRow(t, h, row); rec.Code != 200 {
		t.Fatalf("allow %d: %s", rec.Code, rec.Body.String())
	}
	if !slices.Equal(reads.allowed, []string{"example"}) {
		t.Fatalf("the confirmed registration wrote %v", reads.allowed)
	}
	p.appRequests.appFolder = func(string) string { return applicationTestDir(t) }
	p.appActivity = applicationActivityLog{path: filepath.Join(t.TempDir(), "activity.json")}
	if err := p.applyApplicationRequest(context.Background(), applicationStart{remove: "example"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !slices.Equal(reads.allowed, []string{"example"}) {
		t.Fatalf("the removal requested another permission write: %v", reads.allowed)
	}
}

func TestANotConnectedRequestWritesNoReadRule(t *testing.T) {
	apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
	p, h := applicationPanel(t, apps, manifestText(applicationTestProgram(t), "Example"))
	reads := p.appReadRules.(*applicationReadFake)
	pendingRows(t, h)
	if rec := applicationCall(t, h, "POST", "/apps/pending/connect", `{"name":"example","digest":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a Connect without the shown request: %d", rec.Code)
	}
	if len(reads.allowed) != 0 || len(apps.entries) != 0 {
		t.Fatalf("without the click: allowed %v entries %v", reads.allowed, apps.entries)
	}
	// A removal of another program's entry clears nothing either.
	apps.entries["example"] = fwire.ApplicationDescriptor{Name: "example", Program: filepath.Join(t.TempDir(), "other.exe"), Title: "Other"}
	p.appActivity = applicationActivityLog{path: filepath.Join(t.TempDir(), "activity.json")}
	if err := p.applyApplicationRequest(context.Background(), applicationStart{remove: "example"}); !errors.Is(err, errApplicationNotChanged) || len(reads.allowed) != 0 {
		t.Fatalf("a refused removal made a permission request %v: %v", reads.allowed, err)
	}
}

func TestAFailedReadRuleKeepsTheRegistrationAndSaysSo(t *testing.T) {
	apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
	p, h := applicationPanel(t, apps, manifestText(applicationTestProgram(t), "Example"))
	p.appReadRules.(*applicationReadFake).err = errors.New("permission service down")
	rec := connectRow(t, h, pendingRows(t, h)[0])
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Example is connected to OpenAbstractions.") || !strings.Contains(rec.Body.String(), "permission service down") {
		t.Fatalf("confirm %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := apps.entries["example"]; !ok {
		t.Fatal("a failed rule write undid the registration")
	}
}

// readFilteredDirectory filters Observe the way the Applications service does
// (serve/applications.go): an entry is listed only when the rights policy
// permits application read on app:<name> for the reader.
type readFilteredDirectory struct {
	*applicationDirectoryFake
	policy *rights.DecisionPolicy
	reader rwire.Subject
}

func (d *readFilteredDirectory) Observe(ctx context.Context, cursor string, wait int64) (fwire.ApplicationPage, error) {
	page, err := d.applicationDirectoryFake.Observe(ctx, cursor, wait)
	visible := page.Applications[:0]
	for _, entry := range page.Applications {
		if d.policy.Decide(d.reader, applicationReadAction, applicationResource(entry.Descriptor.Name)).Outcome == rwire.DecisionOutcomePermitted {
			visible = append(visible, entry)
		}
	}
	page.Applications = visible
	return page, err
}

func (d *readFilteredDirectory) listed(t *testing.T) []string {
	t.Helper()
	page, err := d.Observe(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range page.Applications {
		names = append(names, entry.Descriptor.Name)
	}
	return names
}

// panelApplicationRuntime hosts a fresh rights policy that has application
// read in its catalogue and no rule; this test process is its operator, as
// the Panel is the installed runtime's.
func panelApplicationRuntime(t *testing.T) *rights.DecisionPolicy {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "decisions.json"), []string{applicationReadAction, applicationActivateAction})
	if err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.RightsPolicy, o.RightsEndpoint = policy, o.ConfigEndpoint+"-rights"
		o.RightsOperator = func(_ context.Context, peer *identity.Peer) error {
			process, err := peer.Process.AtLeast(listen.Program.Process)
			if err != nil || process.PID != os.Getpid() {
				return rightsservice.ErrOperatorForbidden
			}
			return nil
		}
	})
	return policy
}

func TestTheConfirmedRegistrationListsTheAppForThePanelUntilRevoked(t *testing.T) {
	own(t)
	policy := panelApplicationRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	self := exploreSelf()
	reader := rwire.Subject{Account: self.Account, Program: self.Program}
	apps := &readFilteredDirectory{applicationDirectoryFake: &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}, policy: policy, reader: reader}
	request, _, err := parseApplicationStart(t.Context(), writeApplicationManifest(t, manifestText(applicationTestProgram(t), "Example")), "", "overview")
	if err != nil {
		t.Fatal(err)
	}
	p := &servicePanel{setupApps: apps, appRequests: applicationRequestsFor(t, nil), appActivity: applicationActivityLog{path: filepath.Join(t.TempDir(), "activity.json")}}
	p.recordApplicationRequest(request)
	h := p.handler(applicationTestKey)

	// Fresh runtime: no rule, and showing the row writes none.
	row := pendingRows(t, h)[0]
	if read := policy.ReadRule(reader, applicationReadAction, "app:example"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("a rule exists before the click: %+v", read)
	}
	rec := connectRow(t, h, row)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"message":"Example is connected to OpenAbstractions."}` {
		t.Fatalf("confirm %d: %s", rec.Code, rec.Body.String())
	}
	if got := apps.listed(t); !slices.Equal(got, []string{"example"}) {
		t.Fatalf("Apps lists %v after the confirmed registration", got)
	}
	read := policy.ReadRule(reader, applicationReadAction, "app:example")
	if read.Record == nil || !read.Record.Rule.Permit || read.Record.Why != applicationReadWhy || !sameFile(read.Record.SetBy.Program, self.Program) {
		t.Fatalf("the rule %+v", read)
	}
	// The same edit lets the Panel open the entry (default-policy D4).
	if open := policy.ReadRule(reader, applicationActivateAction, "app:example"); open.Record == nil || !open.Record.Rule.Permit || open.Record.Why != applicationReadWhy || open.Revision != read.Revision {
		t.Fatalf("the activate rule %+v", open)
	}

	// The person revokes it; the Panel no longer lists the app.
	operator, err := panelMachine().ResolveRightsOperator(ctx, exploreLocal)
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := operator.RevokeRuleContext(ctx, read.Revision, rightsclient.Subject(reader), applicationReadAction, "app:example"); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("revoke %+v %v", edit, err)
	}
	if got := apps.listed(t); len(got) != 0 {
		t.Fatalf("Apps lists %v after the revoke", got)
	}

	// The installer updates the same program's entry. The person's removal
	// of the read rule still applies.
	if err := p.applyApplicationRequest(ctx, request); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if got := apps.listed(t); len(got) != 0 || len(apps.entries) != 1 {
		t.Fatalf("Apps lists %v after the reinstall", got)
	}

	// The person can allow the read again and Block activation. The
	// uninstaller then removes the actual entry, keeping both choices.
	resource := "app:example"
	revision := policy.ReadRule(reader, applicationReadAction, resource).Revision
	if edit, err := operator.SetRulesForContext(ctx, revision, []rightsclient.PolicyRule{{
		Subject: rightsclient.Subject(reader), Action: applicationReadAction, Resource: resource, Permit: true,
	}}, 0, "person allowed read"); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("allow %+v %v", edit, err)
	}
	revision = policy.ReadRule(reader, applicationActivateAction, resource).Revision
	if edit, err := operator.SetRulesForContext(ctx, revision, []rightsclient.PolicyRule{{
		Subject: rightsclient.Subject(reader), Action: applicationActivateAction, Resource: resource, Permit: false,
	}}, 0, "person blocked opening"); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("block %+v %v", edit, err)
	}
	want := make([]rwire.RuleRead, len(panelEntryActions))
	for i, action := range panelEntryActions {
		want[i] = policy.ReadRule(reader, action, resource)
	}
	p.appRequests.appFolder = func(string) string { return applicationTestDir(t) }
	if err := p.applyApplicationRequest(ctx, applicationStart{remove: "example"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(apps.entries) != 0 {
		t.Fatalf("the uninstaller kept the entry: %+v", apps.entries)
	}
	for i, action := range panelEntryActions {
		if got := policy.ReadRule(reader, action, resource); !reflect.DeepEqual(got, want[i]) {
			t.Fatalf("removing the entry changed %s: got %+v, want %+v", action, got, want[i])
		}
	}
}

func TestOnlyPersonActionsCallAllowPanelRead(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"allowPanelRead": {
			"application_register.go:registerApplication",
			"application_register.go:registerApplication",
		},
		"registerApplication": {
			"application_pending.go:appsPendingConnect",
			"opencode_connection.go:connectInstalledAgentConnection",
		},
		"appsPendingConnect":              {"application_register.go:applicationRoutes"},
		"connectInstalledAgentConnection": {"opencode_connection_panel.go:installedAgentConnectionRoutes"},
		"installedAgentConnectionRoutesWith": {
			"opencode_connection_panel.go:installedAgentConnectionRoutes",
		},
	}
	callers := make(map[string][]string, len(want))
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			scope := "package initializer"
			var source ast.Node = declaration
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				source, scope = fn.Body, fn.Name.Name
			}
			ast.Inspect(source, func(node ast.Node) bool {
				switch ref := node.(type) {
				case *ast.SelectorExpr:
					if _, tracked := want[ref.Sel.Name]; tracked {
						callers[ref.Sel.Name] = append(callers[ref.Sel.Name], path+":"+scope)
					}
				case *ast.Ident:
					if ref.Name == "connectInstalledAgentConnection" {
						callers[ref.Name] = append(callers[ref.Name], path+":"+scope)
					}
				}
				return true
			})
		}
	}
	for name, expected := range want {
		got := callers[name]
		slices.Sort(got)
		if !slices.Equal(got, expected) {
			t.Errorf("%s callers %v, want %v", name, got, expected)
		}
	}
}

func TestANotConnectedRequestWritesNoRuleOnTheRuntime(t *testing.T) {
	own(t)
	policy := panelApplicationRuntime(t)
	self := exploreSelf()
	reader := rwire.Subject{Account: self.Account, Program: self.Program}
	apps := &readFilteredDirectory{applicationDirectoryFake: &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}, policy: policy, reader: reader}
	request, _, err := parseApplicationStart(t.Context(), writeApplicationManifest(t, manifestText(applicationTestProgram(t), "Example")), "", "overview")
	if err != nil {
		t.Fatal(err)
	}
	p := &servicePanel{setupApps: apps, appRequests: applicationRequestsFor(t, nil)}
	p.recordApplicationRequest(request)
	h := p.handler(applicationTestKey)
	pendingRows(t, h)
	applicationCall(t, h, "POST", "/apps/pending/connect", `{"name":"example","digest":""}`)
	if read := policy.ReadRule(reader, applicationReadAction, "app:example"); read.Outcome != rwire.RuleReadOutcomeUnknown || len(apps.entries) != 0 {
		t.Fatalf("an unconfirmed registration wrote %+v, entries %v", read, apps.entries)
	}
}

func TestInstallerRegistrationKeepsSavedPanelPermissions(t *testing.T) {
	// Each case seeds six audited rules and compares both policy snapshots around registration.
	const registrationFixtureBudget = 30 * time.Second
	own(t)
	policy := panelApplicationRuntime(t)
	self := exploreSelf()
	panel := rwire.Subject{Account: self.Account, Program: self.Program}
	other := rwire.Subject{Account: self.Account, Program: filepath.Join(t.TempDir(), "other.exe")}
	const name = "example"
	resource := applicationResource(name)
	for _, test := range []struct {
		name       string
		priorTitle string
		block      string
		foreign    bool
	}{
		{name: "new", block: applicationReadAction},
		{name: "existing", priorTitle: "Example", block: applicationActivateAction},
		{name: "conflict", priorTitle: "Other program", block: applicationReadAction, foreign: true},
		{name: "update", priorTitle: "Earlier example", block: applicationActivateAction},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), registrationFixtureBudget)
			defer cancel()
			for _, action := range []string{applicationReadAction, applicationActivateAction} {
				permit := action != test.block
				var ttl time.Duration
				if permit {
					ttl = time.Hour
				}
				edit, err := policy.ChangeRuleContext(ctx, revisionOf(t, policy), panel, action, resource,
					rights.RuleEdit{Permit: &permit, By: panel, TTL: ttl, Why: "saved person choice", Exact: true}, func() error { return nil })
				if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("seed %s: %+v %v", action, edit, err)
				}
				saved := policy.ReadRule(panel, action, resource)
				if saved.Outcome != rwire.RuleReadOutcomeFound || saved.Record == nil || saved.Record.Rule.Permit != permit || (saved.Record.Expires != "") != permit {
					t.Fatalf("saved Panel rule %s: %+v", action, saved)
				}
				if err := policy.Set(other, action, resource, !permit); err != nil {
					t.Fatal(err)
				}
				if err := policy.Set(panel, action, applicationResource("unrelated"), permit); err != nil {
					t.Fatal(err)
				}
			}
			before, err := policy.OperatorSnapshot()
			if err != nil {
				t.Fatal(err)
			}

			apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
			p, request := intakePanel(t, apps, manifestText(applicationTestProgram(t), "Example"))
			p.appReadRules = nil
			want := *request.register
			if test.priorTitle != "" {
				prior := *request.register
				prior.Title = test.priorTitle
				if test.foreign {
					prior.Program = other.Program
					want = prior
				}
				apps.entries[name] = prior
			}
			err = p.applyApplicationRequest(ctx, request)
			if (test.foreign && !errors.Is(err, errApplicationNotChanged)) || (!test.foreign && err != nil) {
				t.Fatalf("registration: %v", err)
			}
			if got, ok := apps.entries[name]; !ok || applicationDigest(&got) != applicationDigest(&want) || apps.registers != 1 || apps.removes != 0 {
				t.Fatalf("registration entry %+v, registers %d, removes %d", got, apps.registers, apps.removes)
			}
			after, err := policy.OperatorSnapshot()
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("installer registration changed the saved policy: revision %q became %q: %v", before.Revision, after.Revision, err)
			}
		})
	}
}
