//go:build oa_identitytest && windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// personFolderUpdate is an agent app in the person's folder, connected by
// the Panel's Connect (turnOn), whose next build registers at the same path.
type personFolderUpdate struct {
	run     *selfRegisteredRun
	host    *applicationsHost
	program string
	subject rwire.Subject
	builds  map[string][]byte
}

var personFolderMaker = identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "GB",
	Subject: "Example Software Ltd", Product: "Example Agent", OriginalName: "agent.exe"}

// personFolderBuild is a build of the app with its manifests, told apart by
// tag.
func personFolderBuild(tag string) []byte {
	names, payloads := personFolderResources()
	raw := namedResourcesPE(true, names, payloads)
	return append(raw, []byte("\x00oa-person-folder-build:"+tag)...)
}

// personFolderResources are the app's manifest resources, by name.
func personFolderResources() ([]string, [][]byte) {
	app := starterManifest(starterRequest(grants.NotificationPostAction, `"account"`))
	app.Name, app.Title = fixturePanelApp, "Panel sections"
	app.Offers = appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
		{Name: "host.connect", Class: appmodel.CommandClassEdit}, {Name: "host.add", Class: appmodel.CommandClassEdit}, {Name: "host.suggest", Class: appmodel.CommandClassPropose}}}
	return []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName},
		[][]byte{registrationwire.EncodeManifest(app), registrationwire.EncodePanelManifest(fixturePanelManifest())}
}

// newPersonFolderUpdate places build n, registers it, and connects it as the
// Panel's Connect does. signers maps each tag to its maker; a tag missing
// there is unsigned.
func newPersonFolderUpdate(t *testing.T, signers map[string]identity.Code) *personFolderUpdate {
	t.Helper()
	return newPersonFolderUpdateBuilt(t, signers, personFolderBuild)
}

// newPersonFolderUpdateBuilt is newPersonFolderUpdate with the app's builds
// made by build.
func newPersonFolderUpdateBuilt(t *testing.T, signers map[string]identity.Code, build func(tag string) []byte) *personFolderUpdate {
	t.Helper()
	u := &personFolderUpdate{builds: map[string][]byte{}}
	trust := map[string]identity.Code{}
	for _, tag := range []string{"n", "n1", "other", "unsigned"} {
		u.builds[tag] = build(tag)

		if code, ok := signers[tag]; ok {
			trust[buildSHA(u.builds[tag])] = code
		}
	}
	identity.IdentityTestTrust(t, trust)
	saved := oasetup.ApplicationImagePublisher
	oasetup.ApplicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	t.Cleanup(func() { oasetup.ApplicationImagePublisher = saved })
	self := newSelfRegisteredRun(t)
	agent1478Attach(t, self)
	u.run = self
	u.program = identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "Agent", "agent.exe"))
	installPublisherApp(t, u.program, u.builds["n"])
	u.subject = rwire.Subject{Account: self.f.answerer.Account, Program: u.program}
	panel := self.f.panel.Program
	self.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panel) }
	self.d.operator = func(program string) bool { return identity.SameSubjectProgram(program, panel) }
	r := self.f.a.rights
	r.changedProgramKept = self.f.a.changedProgramKept
	r.changedProgramWaiting = self.f.a.changedProgramWaiting
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == u.subject }); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	if err := r.policy.RegisterAction(grants.NotificationPostAction); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: self.d, policy: r, asks: self.f.a}
	if err := self.d.attachApplicationV3(self.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	self.d.connectRules = r
	r.applications = self.d
	u.host = joinPressWork(t, &applicationsHost{directory: self.d, v3: gateway})
	if _, signed := signers["n"]; !signed {
		// An unsigned build registers after the Panel's Setup pin.
		if got := self.d.expectConnect(self.ctx, self.f.panel, applications.ConnectExpectation{Application: fixturePanelApp, Program: u.program, SHA256: buildSHA(u.builds["n"])}); got.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("Setup pin: %+v", got)
		}
	}
	entry := u.register(t)
	if entry.State != "enabled" {
		u.connect(t, entry.Revision)
	}
	if got := u.connect(t, u.revision(t)); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if !u.enrolled() {
		t.Fatal("the Panel's Connect did not enroll the app")
	}
	return u
}

func (u *personFolderUpdate) register(t *testing.T) applicationV3Registration {
	t.Helper()
	if out := u.run.d.registerApplicationV3(u.run.ctx, u.subject, fileid.Self, u.program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	u.run.d.mu.RLock()
	defer u.run.d.mu.RUnlock()
	return u.run.d.v3.entries[fixturePanelApp]
}

func (u *personFolderUpdate) revision(t *testing.T) string {
	u.run.d.mu.RLock()
	defer u.run.d.mu.RUnlock()
	return u.run.d.v3.entries[fixturePanelApp].Revision
}

// connect is the Panel's Connect button: the operator Connect at revision.
func (u *personFolderUpdate) connect(t *testing.T, revision string) applications.ConnectResult {
	t.Helper()
	return u.host.turnOn(u.run.ctx, u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: revision}, func() error { return nil })
}

func (u *personFolderUpdate) enrolled() bool {
	got := u.run.d.currentAgentEnrollment(u.run.ctx, fixturePanelApp)
	return got.Enrollment != nil && got.Enrollment.State == applications.AgentEnrollmentStateEnrolled
}

// place moves the running build aside and places tag's build at the path,
// as an installer does, and the new build registers itself.
func (u *personFolderUpdate) place(t *testing.T, tag string) applicationV3Registration {
	t.Helper()
	if err := os.Rename(u.program, u.program+"."+tag+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, u.program, u.builds[tag])
	return u.register(t)
}

func (u *personFolderUpdate) questions() int {
	return len(u.run.f.a.book.List(true))
}

// The same maker's next build in the person's folder registers and keeps
// the app connected and enrolled; nobody is asked.
func TestPersonFolderSameMakerUpdateAsksNothing(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	asked := u.questions()
	if entry := u.place(t, "n1"); entry.State != "enabled" {
		t.Fatalf("the same maker's build: %+v", entry)
	}
	if !u.enrolled() {
		t.Fatal("the same maker's build lost the enrollment")
	}
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("the update asked %d questions: %+v", n, u.run.f.a.book.List(true))
	}
}

// Another maker's build at the path carries nothing, and the update asks
// nobody. Its registration answers conflict (identity) today.
func TestPersonFolderOtherMakerCarriesNothing(t *testing.T) {
	stranger := personFolderMaker
	stranger.Organization, stranger.CommonName, stranger.Subject = "Other Publisher Inc", "Other Publisher Inc", "Other Publisher Inc"
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "other": stranger})
	asked := u.questions()
	if err := os.Rename(u.program, u.program+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, u.program, u.builds["other"])
	u.run.d.registerApplicationV3(u.run.ctx, u.subject, fileid.Self, u.program, "")
	if u.enrolled() {
		t.Fatal("another maker's build kept the enrollment")
	}
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("the update asked %d questions", n)
	}
}

// A signed app replaced by an unsigned build carries nothing.
func TestPersonFolderSignedToUnsignedCarriesNothing(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker})
	if err := os.Rename(u.program, u.program+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, u.program, u.builds["unsigned"])
	u.run.d.registerApplicationV3(u.run.ctx, u.subject, fileid.Self, u.program, "")
	if u.enrolled() {
		t.Fatal("an unsigned build kept a signed app's enrollment")
	}
}

// An app the person turned off carries nothing across the same maker's
// update, and nobody is asked.
func TestPersonFolderTurnedOffCarriesNothing(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	current := u.run.d.currentAgentEnrollment(u.run.ctx, fixturePanelApp)
	if got := u.run.d.setAgentEnrollment(u.run.ctx, u.run.f.panel, applications.AgentEnrollmentRequest{Application: fixturePanelApp, ExpectedRevision: current.Enrollment.Revision}); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", got)
	}
	asked := u.questions()
	pin := u.run.f.a.rights.policy.PinOf(u.run.ctx, u.subject)
	u.place(t, "n1")
	if u.enrolled() {
		t.Fatal("a turned-off app was enrolled by an update")
	}
	if got := u.run.f.a.rights.policy.PinOf(u.run.ctx, u.subject); got.Digest != pin.Digest {
		t.Fatalf("a turned-off app's pin moved: %+v", got)
	}
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("the update asked %d questions", n)
	}
}

// A signature that cannot be read now carries nothing, asks nothing and
// refuses nothing; the next registration decides again and carries.
func TestPersonFolderUnreadableSignatureWaitsWithoutQuestion(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	unreadable := true
	u.run.d.imageContinues = func(ctx context.Context, s rwire.Subject, name, key, hash string) (bool, error) {
		if unreadable {
			return false, errors.New("the signature cannot be read now")
		}
		return u.run.f.a.rights.policy.FollowProgramImage(ctx, s, name, key, hash)
	}
	asked := u.questions()
	if entry := u.place(t, "n1"); entry.State != "enabled" {
		t.Fatalf("the registration was refused: %+v", entry)
	}
	if u.enrolled() {
		t.Fatal("an unreadable signature carried the enrollment")
	}
	unreadable = false
	u.register(t)
	if !u.enrolled() {
		t.Fatal("the next registration did not decide again")
	}
	if n := u.questions() - asked; n != 0 {
		t.Fatalf("asked %d questions", n)
	}
}

// An unsigned app in the person's folder whose bytes change at the same
// path registers its name again, and carries neither the enrollment nor the
// app's rules: the changed image is not connected and nothing is allowed
// until the person's one Connect, which enrolls it. The app's rules do not
// follow that Connect yet: rights applies a Connect receipt once.
func TestPersonFolderChangedUnsignedImageCarriesNothing(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	policy := u.run.f.a.rights.policy
	permitted := func() bool {
		return policy.Decide(u.subject, grants.NotificationPostAction, "account").Outcome == rwire.DecisionOutcomePermitted
	}
	if !permitted() {
		t.Fatal("the connected unsigned app holds no rule")
	}
	entry := u.place(t, "n1")
	if u.enrolled() {
		t.Fatal("the changed unsigned image kept the enrollment")
	}
	if permitted() {
		t.Fatal("the changed unsigned image holds the app's rule")
	}
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if !u.enrolled() {
		t.Fatal("one Connect did not enroll the changed image")
	}
}

// After a changed unsigned image, with no question raised before, the
// person's one Connect is the yes to that image: it writes the app's
// declared rules as a new receipt, the pin names the held image, and a Never
// and a permit beyond the declaration both stay.
func TestConnectOfChangedImageWithoutQuestionKeepsPermits(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	r := u.run.f.a.rights
	policy := r.policy
	const extra, never = "abstraction.test/extra", "abstraction.test/never"
	for _, action := range []string{extra, never} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	rules := []rwire.PolicyRule{
		{Subject: u.subject, Action: extra, Resource: "account", Permit: true},
		{Subject: u.subject, Action: never, Resource: "account", Permit: false},
	}
	if _, err := policy.EnsureRules(t.Context(), rules, rights.RuleEdit{By: r.self(), Why: "asked at first use"}, t.Context().Err); err != nil {
		t.Fatal(err)
	}
	decide := func(action string) rwire.DecisionOutcome { return policy.Decide(u.subject, action, "account").Outcome }
	if decide(extra) != rwire.DecisionOutcomePermitted || decide(grants.NotificationPostAction) != rwire.DecisionOutcomePermitted {
		t.Fatal("the connected unsigned app lacks its rules before the update")
	}
	entry := u.place(t, "n1")
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", got)
	}
	if !u.enrolled() {
		t.Fatal("one Connect did not enroll the changed image")
	}
	if got := decide(grants.NotificationPostAction); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("the declared rule after Connect decides %v, want permitted", got)
	}
	if got := decide(extra); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("the permit beyond the declaration decides %v after Connect, want permitted", got)
	}
	if got := policy.PinOf(t.Context(), u.subject); got.Digest != buildSHA(u.builds["n1"]) {
		t.Fatalf("the pin names %s after Connect, want the held image", got.Digest)
	}
	if got := decide(never); got != rwire.DecisionOutcomeDenied {
		t.Fatalf("the person's Never decides %v after Connect, want denied", got)
	}
}

// TestReconnectAfterARuntimeEndBetweenItsWrites: a Connect of a changed
// unsigned image that ended after its rights write and before the
// enrollment is repeated by the person's next Connect: the app is enrolled
// and holds one receipt's rules, Undo of that Connect leaves none, and
// Remove takes every rule away.
func TestReconnectAfterARuntimeEndBetweenItsWrites(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	r := u.run.f.a.rights
	entry := u.place(t, "n1")
	// The rights write of the Connect that ended: a receipt of its own for
	// the held image, and no enrollment.
	image := u.builds["n1"]
	pin := rights.ConnectProgram{Path: u.program, SHA256: buildSHA(image), Size: int64(len(image))}
	rule := rwire.PolicyRule{Subject: u.subject, Action: grants.NotificationPostAction, Resource: "account", Permit: true}
	if _, err := r.policy.WriteConnectRules(t.Context(), fixturePanelApp, strings.Repeat("e", 48), []rwire.PolicyRule{rule},
		[]rights.ConnectProgram{pin}, r.self(), false, t.Context().Err, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("after the rights write alone the enrollment reads enrolled=%v", u.enrolled())
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if !u.enrolled() {
		t.Fatal("the next Connect did not enroll the changed image")
	}
	if got := r.policy.Decide(u.subject, grants.NotificationPostAction, "account").Outcome; got != rwire.DecisionOutcomePermitted {
		t.Fatalf("the declared rule decides %v, want permitted", got)
	}
	held := func() int {
		t.Helper()
		snapshot, err := r.policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, saved := range snapshot.Rules {
			if saved.Permit && identity.SameSubjectProgram(saved.Subject.Program, u.program) {
				n++
			}
		}
		return n
	}
	if n := held(); n != 1 {
		t.Fatalf("the app holds %d rules, want its one declared rule", n)
	}
	// Undo of the later Connect leaves none of the app's rules behind.
	if _, err := r.policy.RemoveConnectRules(t.Context(), fixturePanelApp, standingReceipt(t, r, fixturePanelApp), r.self(), t.Context().Err); err != nil {
		t.Fatal(err)
	}
	if n := held(); n != 0 {
		t.Fatalf("Undo of the later Connect left %d rules", n)
	}
	// A Connect again, then Remove takes every rule away.
	if got := u.connect(t, u.revision(t)); got.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect after Undo: %+v", got)
	}
	if n := held(); n != 1 {
		t.Fatalf("the app holds %d rules after Connect again, want 1", n)
	}
	removed := u.run.d.removeForPerson(u.run.ctx, u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: u.revision(t)}, func() error { return nil })
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("Remove: %+v", removed)
	}
	if n := held(); n != 0 {
		t.Fatalf("Remove left %d of the app's rules", n)
	}
}

// TestAMessageWaitsWhileTheAppWaitsForConnect: while a changed unsigned
// image waits for the person's Connect, the app still stands and a message
// to it waits. After Connect the app is current; after Remove a message to
// it ends as today.
func TestAMessageWaitsWhileTheAppWaitsForConnect(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	d := u.run.d
	awaits := func() bool {
		t.Helper()
		waits, ok := d.agentAwaitsConnect(t.Context(), fixturePanelApp)
		if !ok {
			t.Fatal("the app's state could not be read")
		}
		return waits
	}
	entry := u.place(t, "n1")
	if u.enrolled() || !awaits() {
		t.Fatalf("a changed unsigned image: enrolled=%v, waits=%v; want a waiting app", u.enrolled(), awaits())
	}
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if !u.enrolled() {
		t.Fatal("Connect did not enroll the changed image")
	}
	removed := d.removeForPerson(u.run.ctx, u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: u.revision(t)}, func() error { return nil })
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("Remove: %+v", removed)
	}
	if awaits() {
		t.Fatal("a removed app still waits for Connect")
	}
}

// The person turns the app off while Rights reads the same maker's next
// build. The update carries nothing: the Connect record keeps the image the
// person connected, and the app stays off.
func TestPersonFolderTurnedOffDuringTheUpdateCarriesNothing(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	keptImage := func() string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(u.run.d.dir, connectKeptFile))
		if err != nil {
			t.Fatal(err)
		}
		kept := map[string]connectKept{}
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
		return kept[fixturePanelApp].SHA256
	}
	before := buildSHA(u.builds["n"])
	if err := u.run.d.recordConnectKeep(u.run.ctx, fixturePanelApp, connectKept{Decision: "keep", At: time.Now(), Program: u.program, SHA256: before}); err != nil {
		t.Fatal(err)
	}
	turned := false
	u.run.d.imageContinues = func(ctx context.Context, s rwire.Subject, name, key, hash string) (bool, error) {
		if turned {
			return u.run.f.a.rights.policy.FollowProgramImage(ctx, s, name, key, hash)
		}
		turned = true
		current := u.run.d.currentAgentEnrollment(ctx, fixturePanelApp)
		if got := u.run.d.setAgentEnrollment(ctx, u.run.f.panel, applications.AgentEnrollmentRequest{Application: fixturePanelApp, ExpectedRevision: current.Enrollment.Revision}); got.Outcome != applications.OutcomeApplied {
			t.Errorf("turn off: %+v", got)
		}
		return u.run.f.a.rights.policy.FollowProgramImage(ctx, s, name, key, hash)
	}
	u.place(t, "n1")
	if u.enrolled() {
		t.Fatal("an app turned off during its update was enrolled")
	}
	if got := keptImage(); got != before {
		t.Fatalf("the Connect record of an app turned off during its update moved from %s to %s", before, got)
	}
}

// One Connect settles every open question about the program and image it
// connects: the changed-program question closes unanswered, and a later
// first use of the same image raises no changed-program question again.
func TestOneConnectRetiresTheOpenQuestionsAboutThatProgram(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	entry := u.place(t, "n1")
	image := buildSHA(u.builds["n1"])
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: image}) {
		t.Fatal("the changed program question was not raised")
	}
	open := a.changedProgramQuestion(u.program)
	if open == "" {
		t.Fatal("no open changed program question")
	}
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if id := a.changedProgramQuestion(u.program); id != "" {
		t.Fatalf("the question %s stays open after the Connect", id)
	}
	record, found, err := a.book.ApplicationRecord(open)
	if err != nil || (found && record.Pending()) {
		t.Fatalf("the retired question: %+v found=%v err=%v", record, found, err)
	}
}

// markAtCurrentImage reports whether the app's enrollment mark is enrolled at
// the registered image and revision a message start checks.
func (u *personFolderUpdate) markAtCurrentImage(t *testing.T) bool {
	t.Helper()
	d, ctx := u.run.d, u.run.ctx
	image, err := d.currentAgentImage(ctx, fixturePanelApp)
	if err != nil {
		return false
	}
	current := d.currentAgentEnrollment(ctx, fixturePanelApp)
	if current.Enrollment == nil || current.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		return false
	}
	revision := current.Enrollment.Revision
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	defer d.unlock()
	ok := false
	if err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m := marks[fixturePanelApp]
		ok = m.Agent != nil && m.Agent.State == "enrolled" && m.ProgramKey == image.Key && m.RegistrationRevision == revision
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ok
}

// An Allow of the changed-program question about a changed unsigned image
// runs the Connect's write: the enrollment mark names the new image and
// revision, as a message start checks.
func TestAllowOfAChangedUnsignedImageEnrollsItAsConnectDoes(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	u.place(t, "n1")
	if u.markAtCurrentImage(t) {
		t.Fatal("the changed image is enrolled before any answer")
	}
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: buildSHA(u.builds["n1"])}) {
		t.Fatal("the changed program question was not raised")
	}
	open := a.changedProgramQuestion(u.program)
	if _, outcome, err := a.book.AnswerApplication(open, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	deadline := testWaitDeadline(t)
	for !u.markAtCurrentImage(t) {
		if time.Now().After(deadline) {
			t.Fatal("after Allow the enrollment mark does not name the changed image")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// oldImagePresence puts a live presence of app admitted at the earlier
// image key into the directory, as the earlier program's announcement left
// it. program is the file the announcing process was started as.
func (u *personFolderUpdate) oldImagePresence(t *testing.T, instance, program, key, chat string) string {
	t.Helper()
	d := u.run.d
	if !d.lock(u.run.ctx) {
		t.Fatal(u.run.ctx.Err())
	}
	defer d.unlock()
	owner := u.subject
	owner.Program = program
	d.instances[instance] = applicationLease{application: fixturePanelApp, owner: owner, session: "test",
		value:          legacy.ApplicationInstance{Instance: instance, Contexts: []legacy.ApplicationContext{{Name: chat}}},
		deadline:       d.now().Add(time.Hour),
		agentAdmission: &applicationAgentAdmission{Image: applicationAgentImage{Program: program, Key: key}}}
	return instance
}

// answeringInbox opens the inbox of chat for instance, held by a live
// process, as an earlier program that is answering a message holds it.
func (u *personFolderUpdate) answeringInbox(t *testing.T, instance, chat string) {
	t.Helper()
	call, _ := messages1608CallImage(t, "")
	pin, err := call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pin.Close() })
	d := u.run.d
	if !d.lock(u.run.ctx) {
		t.Fatal(u.run.ctx.Err())
	}
	defer d.unlock()
	if d.nativeInboxes == nil {
		done := make(chan struct{})
		close(done)
		d.nativeInboxes = &nativeInboxBook{d: d, rows: map[string]*nativeInbox{}, cancel: func() {}, done: done, wake: make(chan struct{}, 1)}
	}
	l := d.instances[instance]
	d.nativeInboxes.rows[fixturePanelApp+"\x00"+chat] = &nativeInbox{instance: instance, application: fixturePanelApp, context: chat,
		status: "ready", subject: l.owner, session: l.session, opened: d.now(), seen: d.now(), pin: pin}
	if !d.messageContextLiveLocked(fixturePanelApp, chat) {
		t.Fatal("the answering chat's inbox is not live")
	}
}

func (u *personFolderUpdate) presenceLive(instance string) bool {
	d := u.run.d
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.instances[instance]
	return ok
}

// The person's Connect of a changed image ends the earlier image's idle
// presence. A chat of the earlier image that holds its inbox, answering a
// message, keeps it until the current image opens that inbox, and a
// presence of another program of the app stays.
func TestConnectEndsTheEarlierImagesPresenceAtOnce(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	before, err := u.run.d.currentAgentImage(u.run.ctx, fixturePanelApp)
	if err != nil {
		t.Fatal(err)
	}
	entry := u.place(t, "n1")
	idle := u.oldImagePresence(t, "old-idle", u.program, before.Key, "idle-chat")
	answering := u.oldImagePresence(t, "old-answering", u.program, before.Key, "answering-chat")
	u.answeringInbox(t, answering, "answering-chat")
	second := u.oldImagePresence(t, "second-program", filepath.Join(filepath.Dir(u.program), "second.exe"), "second-key", "second-chat")
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if u.presenceLive(idle) {
		t.Fatal("the earlier image's idle presence outlived the Connect")
	}
	if got := u.run.d.receiverAbsence(u.run.ctx, fixturePanelApp, "idle-chat"); got == "receiver_withdrawn" {
		t.Fatal("the earlier image's idle chat reads withdrawn")
	}
	if !u.presenceLive(answering) {
		t.Fatal("the Connect ended the presence of a chat that is answering a message")
	}
	if !u.presenceLive(second) {
		t.Fatal("the Connect ended the presence of another program of the app")
	}
}

// The person's Allow of a changed image ends the earlier image's presence as
// the Connect does.
func TestAllowEndsTheEarlierImagesPresenceAtOnce(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	before, err := u.run.d.currentAgentImage(u.run.ctx, fixturePanelApp)
	if err != nil {
		t.Fatal(err)
	}
	u.place(t, "n1")
	instance := u.oldImagePresence(t, "old-idle", u.program, before.Key, "idle-chat")
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: buildSHA(u.builds["n1"])}) {
		t.Fatal("the changed program question was not raised")
	}
	if _, outcome, err := a.book.AnswerApplication(a.changedProgramQuestion(u.program), "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	deadline := testWaitDeadline(t)
	for u.presenceLive(instance) {
		if time.Now().After(deadline) {
			t.Fatal("the earlier image's presence outlived the Allow")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// allowPin moves the app's image pin from one build to another as the
// person's Allow does, and stops there: the enrollment mark is not written.
func (u *personFolderUpdate) allowPin(t *testing.T, from, to string) {
	t.Helper()
	changed, err := u.run.d.connectRules.policy.ResolveChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds[from]), buildSHA(u.builds[to]))
	if err != nil || !changed {
		t.Fatal("the Allow's pin did not move", changed, err)
	}
}

// A runtime stop between the Allow's pin and its enrollment mark leaves the
// pin on the registered image; the app's next registration writes the mark.
func TestRegistrationFinishesAnAllowStoppedBeforeItsMark(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	u.place(t, "n1")
	u.answerKeepUnapplied(t, "n", "n1")
	u.allowPin(t, "n", "n1")
	if u.markAtCurrentImage(t) {
		t.Fatal("the mark moved without the Allow's second write")
	}
	u.register(t)
	if !u.markAtCurrentImage(t) {
		t.Fatal("the registration did not finish the allowed image's enrollment")
	}
}

// answerKeepUnapplied records the person's Allow of the changed-program
// question about to and applies nothing, as a runtime stopped before the
// answer's edits leaves it.
func (u *personFolderUpdate) answerKeepUnapplied(t *testing.T, from, to string) {
	t.Helper()
	a := u.run.f.a
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds[from]), rights.AppImage{Digest: buildSHA(u.builds[to])}) {
		t.Fatal("the changed program question was not raised")
	}
	open := a.changedProgramQuestion(u.program)
	a.forgetChangedProgram(open)
	if _, outcome, err := a.book.AnswerApplication(open, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
}

// A pin at the registered image that no Allow of the person made, such as a
// first pin, leaves the enrollment mark where it is at registration.
func TestRegistrationFollowsNoPinThePersonDidNotAllow(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	u.place(t, "n1")
	u.allowPin(t, "n", "n1")
	u.register(t)
	if u.markAtCurrentImage(t) {
		t.Fatal("the registration took a pin without the person's Allow as their Allow")
	}
}

// connectRecordImage is the image the app's Connect record names.
func (u *personFolderUpdate) connectRecordImage(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(u.run.d.dir, connectKeptFile))
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]connectKept{}
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	return kept[fixturePanelApp].SHA256
}

// Two Allows close together: the first is held after it read the file, the
// file is rewritten in place and the second Allow finishes; the first then
// follows nothing, so the pin and the Connect record name one image.
func TestEarlierAllowDoesNotFollowPastThePin(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	u.place(t, "n1")
	u.allowPin(t, "n", "n1")
	hashed, release := make(chan struct{}), make(chan struct{})
	allowedImageHashed = func() {
		allowedImageHashed = nil
		close(hashed)
		<-release
	}
	t.Cleanup(func() { allowedImageHashed = nil })
	first := make(chan error, 1)
	go func() { first <- u.run.d.followAllowedImage(u.run.ctx, u.program, buildSHA(u.builds["n1"])) }()
	select {
	case <-hashed:
	case <-u.run.ctx.Done():
		t.Fatal(u.run.ctx.Err())
	}
	if err := os.WriteFile(u.program, u.builds["unsigned"], 0o700); err != nil {
		t.Fatal(err)
	}
	u.register(t)
	u.allowPin(t, "n1", "unsigned")
	if err := u.run.d.followAllowedImage(u.run.ctx, u.program, buildSHA(u.builds["unsigned"])); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	pinned, err := u.run.d.programPinImage(u.run.ctx, u.program)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.connectRecordImage(t); !strings.EqualFold(got, pinned) {
		t.Fatalf("the Connect record names %s and the pin %s", got, pinned)
	}
}
