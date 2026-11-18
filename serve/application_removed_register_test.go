package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type removalRun struct {
	t         *testing.T
	d         *applicationDirectory
	policy    *runtimeRights
	questions *runtimeAsks
	gateway   *applicationV3Gateway
	program   string
	self      rights.Subject
	panel     rights.Subject
}

// newRemovalRun composes the runtime's rights policy, asks and applications
// directory, and records the person's earlier allowance for the program to
// register itself, so the removal alone refuses it.
func newRemovalRun(t *testing.T) *removalRun {
	skipWithoutScreenSession(t)
	ctx := t.Context()
	options, _ := isolatedRuntime(t)
	policy, err := composeRights(options)
	closeRightsAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	host, _, err := composeApplications(ctx, options, policy, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	d := host.directory
	if err := d.attachApplicationV3(ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	questions, err := composeOpenAsks(t, options, policy, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	questions.keepAgentEnrollments(ctx, d)
	program := registration1459Program("comfyui-connector.exe")
	run := &removalRun{t: t, d: d, policy: policy, questions: questions, program: program,
		gateway: &applicationV3Gateway{directory: d, policy: policy},
		self:    rights.Subject{Account: d.owner, Program: program},
		panel:   rights.Subject{Account: d.owner, Program: policy.operators[0]}}
	if err := policy.install([]string{ActionApplicationRegisterSelf, ActionApplicationManage}, nil); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(run.self, ActionApplicationRegisterSelf, "account", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(run.panel, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	return run
}

func (run *removalRun) register(name, title string) applicationV3RegistrationChange {
	run.t.Helper()
	if out := run.d.authorized(run.t.Context(), run.self, ActionApplicationRegisterSelf, "account"); out != wire.ApplicationOutcomeApplied {
		run.t.Fatalf("the rights policy refused the self registration: %v", out)
	}
	v, f := registration1459File(run.t, name, run.program, title)
	return run.d.publishApplicationV3(run.t.Context(), v, f, "self", "")
}

func (run *removalRun) questionCount() int {
	run.t.Helper()
	records, _, err := run.questions.book.ApplicationHistoryScoped()
	if err != nil {
		run.t.Fatal(err)
	}
	return len(records)
}

func (run *removalRun) removeForPerson(name string) applications.Change {
	run.t.Helper()
	request := applications.ChangeRequest{Application: name, ExpectedRevision: run.d.v3.entries[name].Revision}
	if out, err := (&applicationsOperatorReceiver{host: &applicationsHost{directory: run.d}}).RemoveForPerson(request); err != nil || out.Outcome != applications.OutcomeForbidden {
		run.t.Fatalf("RemoveForPerson without the Panel's call: %+v %v", out, err)
	}
	return run.d.removeForPerson(run.t.Context(), run.panel, request, func() error { return nil })
}

func (run *removalRun) connect(name, revision string) applications.ConnectResult {
	run.t.Helper()
	return run.gateway.connectManifest(run.t.Context(), run.panel, applications.ChangeRequest{Application: name, ExpectedRevision: revision}, func() error { return nil })
}

// TestRemovedApplicationStaysRemovedOnSelfRegister registers an app the way
// its connector does, removes it as the person, and registers it again the
// way an automatic Finish does: under the same name, then under a new name
// from the same program, then through applications@2. Each reads forbidden
// reason removed and asks nothing. The person's Connect of the removal
// clears it, and the next registration applies.
func TestRemovedApplicationStaysRemovedOnSelfRegister(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	removed := run.removeForPerson("comfyui")
	if removed.Outcome != applications.OutcomeApplied || removed.Revision == "" {
		t.Fatalf("remove for person: %+v", removed)
	}
	asked := run.questionCount()
	for _, name := range []string{"comfyui", "comfyui-2"} {
		if out := run.register(name, "ComfyUI"); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
			t.Fatalf("an automatic register of %s after the person's Remove: %+v", name, out)
		}
		if _, ok := run.d.v3.entries[name]; ok {
			t.Fatalf("%s is registered again", name)
		}
	}
	legacy := wire.ApplicationDescriptor{Name: "comfyui", Program: run.program, Title: "ComfyUI"}
	if out := run.d.register(t.Context(), run.self, legacy); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("an applications@2 register after the person's Remove: %+v", out)
	}
	if got := run.questionCount(); got != asked {
		t.Fatalf("a refused registration asked the person: %d questions, had %d", got, asked)
	}
	stale := removed.Revision[:47] + "0"
	if stale == removed.Revision {
		stale = removed.Revision[:47] + "1"
	}
	if out := run.connect("comfyui", stale); out.Outcome != applications.ConnectOutcomeConflict {
		t.Fatalf("a stale removal Connect: %+v", out)
	}
	if out := run.connect("comfyui", removed.Revision); out.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("the person's Connect of the removal: %+v", out)
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register after Connect: %+v", out)
	}
}

// TestUnreadableRemovalsKeepConnectOpen damages the removal records. An
// automatic registration reads forbidden reason removed; the person's Connect
// keeps the damaged bytes as removed.json.<time>.damaged, rewrites the records,
// and the next registration applies. A second damaged file keeps its own copy.
func TestUnreadableRemovalsKeepConnectOpen(t *testing.T) {
	run := newRemovalRun(t)
	if err := os.WriteFile(applicationRemovalsPath(run.d.v3.dir), []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("register over damaged records: %+v", out)
	}
	revision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	if out := run.connect("comfyui", revision); out.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("the person's Connect over damaged records: %+v", out)
	}
	damaged := applicationRemovalsPath(run.d.v3.dir) + ".*" + applicationRemovalsDamagedSuffix
	if copies, _ := filepath.Glob(damaged); len(copies) != 1 {
		t.Fatalf("damaged copies after the first Connect: %v", copies)
	} else if kept, err := os.ReadFile(copies[0]); err != nil || string(kept) != "{damaged" {
		t.Fatalf("damaged records kept: %q %v", kept, err)
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register after Connect: %+v", out)
	}
	if err := os.WriteFile(applicationRemovalsPath(run.d.v3.dir), []byte("{damaged again"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run.connect("comfyui-2", revision); out.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("the person's Connect over damaged records again: %+v", out)
	}
	if copies, _ := filepath.Glob(damaged); len(copies) != 2 {
		t.Fatalf("a second damaged file overwrote the first copy: %v", copies)
	}
}

// TestFactoryResetListsRemovals keeps the removal records in the reset
// inventory, beside the registration folder.
func TestFactoryResetListsRemovals(t *testing.T) {
	r, paths := resetFixture(t)
	state := filepath.Dir(nativeRegistrationPath(filepath.Join(r.Local, "openabstractions", "runtime-v1")))
	if want := filepath.Join(state, applicationRemovalsFile); !slices.Contains(paths, want) {
		t.Fatalf("reset inventory lacks %s: %v", want, paths)
	}
}

// TestFailedRemoveKeepsNoRecord fails the index write of the person's Remove.
// The entry stays, and no record refuses its program under another name.
func TestFailedRemoveKeepsNoRecord(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	saved := run.d.v3.beforeWrite
	run.d.v3.beforeWrite = func(_ context.Context, next map[string]applicationV3Registration) error {
		if _, kept := next["comfyui"]; !kept {
			return errors.New("index write refused")
		}
		return nil
	}
	if out := run.removeForPerson("comfyui"); out.Outcome == applications.OutcomeApplied {
		t.Fatalf("a Remove whose index write failed: %+v", out)
	}
	run.d.v3.beforeWrite = saved
	if _, ok := run.d.v3.entries["comfyui"]; !ok {
		t.Fatal("the entry went with a failed index write")
	}
	all, err := run.d.v3.readRemovals(t.Context())
	if err != nil || len(all.Removals) != 0 {
		t.Fatalf("a failed Remove left records: %+v %v", all, err)
	}
	if out := run.register("comfyui-2", "ComfyUI"); out.Reason == "removed" {
		t.Fatalf("the program under another name after a failed Remove: %+v", out)
	}
}

// TestRemovalRefusalWritesOneActivityLine registers a removed app three times.
// Each reads forbidden reason removed, and Activity holds one line.
func TestRemovalRefusalWritesOneActivityLine(t *testing.T) {
	run := newRemovalRun(t)
	lines := 0
	run.d.activity = func(event, _ string, _ map[string]string) {
		if event == "application.removed_refused" {
			lines++
		}
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	if out := run.removeForPerson("comfyui"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove for person: %+v", out)
	}
	for range 3 {
		if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
			t.Fatalf("an automatic register after the person's Remove: %+v", out)
		}
	}
	if lines != 1 {
		t.Fatalf("Activity lines for one removal: %d", lines)
	}
}

// TestRemovedNameRefusedToOperatorRegister removes an app as the person. An
// operator program's registration of that name, such as an installer's,
// reads forbidden reason removed. RemovalsForPerson lists the removal with
// the revision the person's Connect takes.
func TestRemovedNameRefusedToOperatorRegister(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	removed := run.removeForPerson("comfyui")
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove for person: %+v", removed)
	}
	if out := run.d.authorized(t.Context(), run.panel, ActionApplicationManage, "account"); out != wire.ApplicationOutcomeApplied {
		t.Fatalf("the rights policy refused the operator: %v", out)
	}
	v, f := registration1459File(t, "comfyui", run.program, "ComfyUI")
	if out := run.d.publishApplicationV3(t.Context(), v, f, "operator", ""); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("an operator register after the person's Remove: %+v", out)
	}
	page := run.d.removalsForPerson(t.Context(), run.panel, "", func() error { return nil })
	if page.Outcome != applications.OutcomePage || len(page.Removals) != 1 || page.Removals[0].Application != "comfyui" ||
		page.Removals[0].Revision != removed.Revision || page.Removals[0].Title != "ComfyUI" || page.Cursor != "" {
		t.Fatalf("removals: %+v", page)
	}
}

// TestRemovalIsPanelOnly reads and writes removals from callers other than
// the bound Panel: an operator@1 call without a Panel proof and a caller
// whose Panel proof fails. Each reads forbidden reason caller and changes
// nothing.
func TestRemovalIsPanelOnly(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	receiver := &applicationsOperatorReceiver{host: &applicationsHost{directory: run.d}}
	request := applications.ChangeRequest{Application: "comfyui", ExpectedRevision: run.d.v3.entries["comfyui"].Revision}
	notPanel := func() error { return os.ErrPermission }
	if out, err := receiver.RemovalsForPerson(""); err != nil || out.Outcome != applications.OutcomeForbidden {
		t.Fatalf("RemovalsForPerson without a Panel call: %+v %v", out, err)
	}
	if out, err := receiver.Connect(request); err != nil || out.Outcome != applications.ConnectOutcomeForbidden {
		t.Fatalf("Connect without a Panel call: %+v %v", out, err)
	}
	if out := run.d.removeForPerson(t.Context(), run.panel, request, notPanel); out.Outcome != applications.OutcomeForbidden || out.Reason != "caller" {
		t.Fatalf("RemoveForPerson from another program: %+v", out)
	}
	if out := run.d.removalsForPerson(t.Context(), run.panel, "", notPanel); out.Outcome != applications.OutcomeForbidden {
		t.Fatalf("RemovalsForPerson from another program: %+v", out)
	}
	app := rights.Subject{Account: run.d.owner, Program: run.program}
	if out := run.d.removeForPerson(t.Context(), app, request, func() error { return nil }); out.Outcome == applications.OutcomeApplied {
		t.Fatalf("the app removed itself as the person: %+v", out)
	}
	if _, ok := run.d.v3.entries["comfyui"]; !ok {
		t.Fatal("a refused RemoveForPerson removed the entry")
	}
}

// TestClearRewritesDamagedRemovals sends the Panel's Clear, a Connect of a
// name outside the app-name grammar, over damaged records and over clean
// ones. Damaged records read applied and are rewritten empty; clean records
// read conflict and stay.
func TestClearRewritesDamagedRemovals(t *testing.T) {
	run := newRemovalRun(t)
	revision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	if out := run.connect("removed records", revision); out.Outcome != applications.ConnectOutcomeConflict {
		t.Fatalf("Clear over clean records: %+v", out)
	}
	if err := os.WriteFile(applicationRemovalsPath(run.d.v3.dir), []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run.connect("removed records", revision); out.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Clear over damaged records: %+v", out)
	}
	if all, err := run.d.v3.readRemovals(t.Context()); err != nil || len(all.Removals) != 0 {
		t.Fatalf("records after Clear: %+v %v", all, err)
	}
}

// TestConnectDropsTheEarlierRemovesBlock holds a register_self Block that a
// person's Remove wrote before removal records existed. The person's Connect
// of the app removes it, and a Block with another reason stays.
func TestConnectDropsTheEarlierRemovesBlock(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	host := joinPressWork(t, &applicationsHost{directory: run.d, integrationCalls: pictureIntegrations{}, v3: run.gateway})
	connect := func() {
		t.Helper()
		request := applications.ChangeRequest{Application: "comfyui", ExpectedRevision: run.d.v3.entries["comfyui"].Revision}
		host.turnOn(t.Context(), run.panel, request, func() error { return nil })
	}
	blocked := func() bool {
		read := run.policy.policy.ReadRule(run.self, ActionApplicationRegisterSelf, "account")
		return read.Record != nil && !read.Record.Rule.Permit
	}
	if err := run.policy.blockRegisterSelfBecause(run.program, "removed by the person from OpenAbstractions"); err != nil || !blocked() {
		t.Fatalf("the earlier Block: %v", err)
	}
	connect()
	if blocked() {
		t.Fatal("the earlier Remove's Block stayed after the person's Connect")
	}
	if err := run.policy.blockRegisterSelfBecause(run.program, "blocked on Permissions"); err != nil {
		t.Fatal(err)
	}
	connect()
	if !blocked() {
		t.Fatal("Connect removed a Block the person made on Permissions")
	}
}
