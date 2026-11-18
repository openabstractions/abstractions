//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const allowApp = "editor"

// allowRun is a runtime with an app that registered itself and waits for
// the person's answer, with the real rights policy, Asks Book and Turn on.
type allowRun struct {
	*selfRegisteredRun
	program string
	subject rwire.Subject
	turnOn  func(ctx context.Context, name, revision string, authorize func() error) applications.ConnectResult
}

func allowRequest(action, resource, purpose string) registration.RequestedPermission {
	raw, _ := json.Marshal(resource)
	return registration.RequestedPermission{Action: action, Resource: string(raw), Purpose: purpose}
}

// allowRequests are the fixture's requests: two Connect writes and one it
// never writes for an app.
var allowRequests = []registration.RequestedPermission{
	allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
	allowRequest(rights.ActionQuestionAsk, rights.ResourceAccount, "To check with you"),
	allowRequest(ActionApplicationManage, rights.ResourceAccount, "To manage other apps"),
}

func newAllowRun(t *testing.T, requests []registration.RequestedPermission) *allowRun {
	t.Helper()
	run := newSelfRegisteredRun(t)
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	run.f.a.rights.policy.Definitions = catalog
	if err := run.d.attachApplicationV3(run.ctx, (&applicationV3Gateway{policy: run.f.a.rights}).decoder); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights.policy
	for _, r := range requests {
		_ = policy.RegisterAction(r.Action)
	}
	program := filepath.Join(t.TempDir(), "editor.exe")
	writeAllowManifest(t, program, requests)
	a := &allowRun{selfRegisteredRun: run}
	a.program = seedPendingSelfRegistration(t, run.ctx, run.d, allowApp, program)
	a.subject = rwire.Subject{Account: run.f.answerer.Account, Program: a.program}
	run.d.connectRules = run.f.a.rights
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	host := joinPressWork(t, &applicationsHost{directory: run.d, v3: &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}})
	a.turnOn = func(ctx context.Context, name, revision string, authorize func() error) applications.ConnectResult {
		return host.carryOutAllow(ctx, run.f.panel, name, revision, authorize)
	}
	run.d.allowTurnOn = a.turnOn
	return a
}

// writeAllowManifest writes the app's program file carrying a manifest with
// requests.
func writeAllowManifest(t *testing.T, program string, requests []registration.RequestedPermission) {
	t.Helper()
	writeAllowManifestTitled(t, program, "Editor", requests)
}

func writeAllowManifestTitled(t *testing.T, program, title string, requests []registration.RequestedPermission) {
	t.Helper()
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: allowApp, Title: title,
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Requests: requests})
	if err := os.WriteFile(program, manifestPE(raw, false), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedPendingSelfRegistration records program's manifest as an app that
// registered itself and waits for the person, as a self registration's
// publish does, and returns the program as the registration names it.
func seedPendingSelfRegistration(t *testing.T, ctx context.Context, d *applicationDirectory, name, program string) string {
	t.Helper()
	held, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	program = identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))
	_, digest, err := d.v3.decode(held.Bytes, program, held)
	if err != nil {
		t.Fatal(err)
	}
	file := applicationV3ManifestFile{Raw: slices.Clone(held.Bytes), Panel: slices.Clone(held.Panel), Digest: digest,
		Source: applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof},
		Image:  held.ImageSHA256, ImageSize: held.ImageSize}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if d.registeredSelf != nil {
			d.registeredSelf(name)
		}
	}()
	d.mu.Lock()
	defer d.unlock()
	if err := d.withRegistrationStorageLocked(ctx, func(legacyEntries map[string]legacy.ApplicationDescriptor) error {
		next := maps.Clone(d.v3.entries)
		next[name] = applicationV3Registration{Revision: revision, FileRevision: revision, FileHash: applicationV3Hash(raw), State: "pending", Source: "self"}
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, d.v3.filePath(revision), store.Value{}, raw); err != nil {
			return err
		}
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		d.v3.files[name] = file
		return d.projectApplicationV3Locked(legacyEntries)
	}); err != nil {
		t.Fatal(err)
	}
	return program
}

func (a *allowRun) permitted(t *testing.T, action, resource string) bool {
	t.Helper()
	return a.f.a.rights.decide(a.ctx, a.subject, action, resource).Outcome == rwire.DecisionOutcomePermitted
}

func (a *allowRun) state() string {
	a.d.mu.Lock()
	defer a.d.mu.Unlock()
	return a.d.v3.entries[allowApp].State
}

func (a *allowRun) waitDone(t *testing.T, id string) {
	t.Helper()
	waitUnfollowed(t, a.k, id)
	if e, ok := a.d.readQuestionGrants(id); !ok || !e.Done {
		t.Fatalf("the Allow on %s is not finished: %+v %v", id, e, ok)
	}
}

// shownGrants is the list question id showed, read by its recorded digest.
func (a *allowRun) shownGrants(t *testing.T, id string) []questionGrant {
	t.Helper()
	entry, ok := a.d.readQuestionGrants(id)
	if !ok {
		t.Fatalf("question %s recorded no list", id)
	}
	list, err := a.d.loadQuestionGrants(entry.Digest)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// The question lists the requests Connect writes and leaves out the one it
// never writes for an app; Allow turns the app on and grants exactly the
// listed requests, compared one by one with the lines shown.
func TestAllowGrantsTheManifestItShowed(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	shown := a.shownGrants(t, q.ID)
	var lines []string
	for _, g := range shown {
		lines = append(lines, g.Words)
	}
	if q.Key != asks.ConnectKey || q.Content == nil || q.Content.Slots["requests"] != strings.Join(lines, asks.SelfRegisteredSeparator) {
		t.Fatalf("question %s %+v shows other lines than its list %v", q.Key, q.Content, lines)
	}
	if len(shown) != 2 || slices.ContainsFunc(shown, func(g questionGrant) bool { return g.Action == ActionApplicationManage }) {
		t.Fatalf("the list: %+v", shown)
	}
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	if a.state() != "enabled" {
		t.Fatalf("the app after Allow: %s", a.state())
	}
	for _, g := range shown {
		if !a.permitted(t, g.Action, g.Resource) {
			t.Fatalf("Allow did not grant the shown line %q (%s %s)", g.Words, g.Action, g.Resource)
		}
	}
	if a.permitted(t, ActionApplicationManage, rights.ResourceAccount) {
		t.Fatal("Allow granted a request the question did not show")
	}
}

// An index that names another list than the one the question showed
// grants nothing, and the person is asked again.
func TestIndexNamingAnotherListAsksAgain(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	earlier := a.shownGrants(t, q.ID)[1:]
	raw, digest := encodeQuestionGrants(earlier)
	if err := a.d.storeQuestionGrants(raw, digest); err != nil {
		t.Fatal(err)
	}
	if err := a.d.changeQuestionGrants(a.ctx, q.ID, func(e questionGrantsEntry, _ bool) *questionGrantsEntry { e.Digest = digest; return &e }); err != nil {
		t.Fatal(err)
	}
	answer(t, a.f, q.ID, "keep")
	waitDirectory(t, a.d, func() bool {
		_, mark, ok := (&selfRegisteredQuestions{d: a.d}).selfEntry(allowApp)
		return ok && mark.Question != "" && mark.Question != q.ID
	})
	if a.state() != "pending" || a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatalf("a changed manifest's Allow: state %s", a.state())
	}
	again := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if again.ID == q.ID || !again.Pending() {
		t.Fatalf("the question asked again: %+v", again)
	}
}

// A request the person set to Never stays Never after Allow.
func TestAllowKeepsTheNeverOfARequest(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if err := a.f.a.rights.policy.Set(a.subject, grants.ContentRemoveAction, grants.ContentRemoveAccount, false); err != nil {
		t.Fatal(err)
	}
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("Allow replaced the person's Never")
	}
	if !a.permitted(t, rights.ActionQuestionAsk, rights.ResourceAccount) {
		t.Fatal("Allow did not grant the other shown line")
	}
}

// A stop between the Keep and the grants: the next start finishes the Allow
// after checking it again.
func TestCrashAfterKeepFinishesAtStart(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	a.d.allowTurnOn = nil
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	answer(t, a.f, q.ID, "keep")
	waitDirectory(t, a.d, func() bool { return a.state() == "enabled" })
	waitUnfollowed(t, a.k, q.ID)
	if e, ok := a.d.readQuestionGrants(q.ID); !ok || e.Done || a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatalf("the interrupted Allow: %+v %v", e, ok)
	}
	a.d.allowTurnOn = a.turnOn
	a.k.resume()
	if e, ok := a.d.readQuestionGrants(q.ID); !ok || !e.Done {
		t.Fatalf("the start did not finish the Allow: %+v %v", e, ok)
	}
	if !a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("the start did not finish the Allow")
	}
}

// A question in the form 0.9.0 and its previews recorded, with no list,
// keeps the app on Allow and grants nothing more.
func TestOldRecordAllowGrantsNothingMore(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	name := a.k.selfName(allowApp)
	v, mark, ok := a.k.selfEntry(name)
	if !ok {
		t.Fatal("the app is not waiting")
	}
	id := keepQuestion(t, a.selfRegisteredRun, "Editor", mark.boundProgram(v))
	if !a.k.setQuestion(name, mark.boundProgram(v), id, mark.registrationRevision()) {
		t.Fatal("the old question was not recorded with the registration")
	}
	answer(t, a.f, id, "keep")
	a.k.apply(mustRecord(t, a, id), name, mark.boundProgram(v))
	if a.state() != "enabled" {
		t.Fatalf("the old record's Allow: state %s", a.state())
	}
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("an old record's Allow granted a request")
	}
}

func mustRecord(t *testing.T, a *allowRun, id string) asks.Record {
	t.Helper()
	record, found, err := a.f.a.book.ApplicationRecord(id)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	return record
}

func (a *allowRun) askedAgain(t *testing.T, first string) {
	t.Helper()
	waitUnfollowed(t, a.k, first)
	again := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if again.ID == first || !again.Pending() || a.state() != "pending" || a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatalf("after the Allow on %s: %+v, state %s", first, again, a.state())
	}
}

// A question whose recorded list is lost grants nothing on Allow, and the
// person is asked again.
func TestLostIndexGrantsNothing(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if err := os.Remove(a.d.questionGrantsIndex()); err != nil {
		t.Fatal(err)
	}
	answer(t, a.f, q.ID, "keep")
	a.askedAgain(t, q.ID)
}

// The person takes back what Allow granted; a start that finds the Allow
// unfinished in the index sees its receipt in the rights and writes
// nothing again.
func TestRemovedGrantStaysRemovedAfterAnInterruptedAllow(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	if _, err := a.f.a.rights.policy.RemoveConnectRules(a.ctx, allowApp, standingReceipt(t, a.f.a.rights, allowApp), a.f.panel, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("the Undo left the grant")
	}
	if err := a.d.changeQuestionGrants(a.ctx, q.ID, func(e questionGrantsEntry, _ bool) *questionGrantsEntry { e.Done = false; return &e }); err != nil {
		t.Fatal(err)
	}
	a.k.finishAllowedAtStart()
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("the start wrote the removed grant again")
	}
	// The Allow itself, carried out again, answers that it was.
	entry, _ := a.d.readQuestionGrants(q.ID)
	record, _, _ := a.f.a.book.ApplicationRecord(q.ID)
	entry.Done = false
	a.k.grantAllowed(record, entry)
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("a second Allow wrote the removed grant again")
	}
}

// interruptedAllow answers Keep on a's question and stops before its
// grants, as a crash between the two does.
func interruptedAllow(t *testing.T, a *allowRun) string {
	t.Helper()
	a.d.allowTurnOn = nil
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	answer(t, a.f, q.ID, "keep")
	waitDirectory(t, a.d, func() bool { return a.state() == "enabled" })
	waitUnfollowed(t, a.k, q.ID)
	a.d.allowTurnOn = a.turnOn
	return q.ID
}

// A start whose first rights epoch read fails carries out an interrupted
// Allow once the comparison finds the same epoch, exactly once, and never
// when the epoch differs.
func TestAnInterruptedAllowWaitsForTheRightsEpoch(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(map[bool]string{true: "same epoch", false: "new epoch"}[same], func(t *testing.T) {
			a := newAllowRun(t, allowRequests)
			id := interruptedAllow(t, a)
			// This version's own Book, made from the fixture's, at the epoch
			// of the start before.
			dir := filepath.Dir(a.f.bookPath)
			everyReceipt := func(string) (bool, error) { return true, nil }
			at := func(epoch string, err error) func() (string, error) {
				return func() (string, error) { return epoch, err }
			}
			before, err := asks.OpenApplicationBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := before.OpenAfterRights(t.Context(), at("epoch-1", nil), everyReceipt); err != nil {
				t.Fatal(err)
			}
			book, err := asks.OpenApplicationBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.k.a.book = book
			if _, err := book.OpenAfterRights(t.Context(), at("", errors.New("the decisions file could not be read")), everyReceipt); err == nil {
				t.Fatal("an unreadable epoch opened the Book")
			}
			a.k.finishAllowedAtStart()
			if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
				t.Fatal("the Allow was carried out before the rights epoch was compared")
			}
			epoch := "epoch-1"
			if !same {
				epoch = "epoch-after-reset"
			}
			if _, err := book.OpenAfterRights(t.Context(), at(epoch, nil), everyReceipt); err != nil {
				t.Fatal(err)
			}
			// The start resumes its questions after the comparison; a second
			// resume finds the Allow finished.
			a.k.resume()
			a.k.resume()
			e, _ := a.d.readQuestionGrants(id)
			if got := a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount); got != same {
				t.Fatalf("the Allow carried out: %v, want %v (%+v)", got, same, e)
			}
			if same {
				if done, err := a.f.a.rights.policy.AppliedFirstUseAllowContext(a.ctx, id); err != nil || !done || !e.Done {
					t.Fatalf("the Allow was not finished once: %v %v %+v", done, err, e)
				}
			}
		})
	}
}

// The app publishes a new manifest between the question and the Allow: the
// Allow grants nothing, and the person is asked about the new manifest.
func TestRepublishedManifestAsksAgain(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	republished := append(slices.Clone(allowRequests), allowRequest(grants.NotificationPostAction, rights.ResourceAccount, "To tell you when it is done"))
	program := filepath.Join(t.TempDir(), "editor.exe")
	writeAllowManifest(t, program, republished)
	_ = a.f.a.rights.policy.RegisterAction(grants.NotificationPostAction)
	seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
	before := map[string]bool{}
	for _, g := range a.shownGrants(t, q.ID) {
		before[g.Action] = a.permitted(t, g.Action, g.Resource)
	}
	answer(t, a.f, q.ID, "keep")
	waitUnfollowed(t, a.k, q.ID)
	if a.state() != "pending" {
		t.Fatalf("the Allow on the earlier manifest's question: state %s", a.state())
	}
	for _, g := range a.shownGrants(t, q.ID) {
		if !before[g.Action] && a.permitted(t, g.Action, g.Resource) {
			t.Fatalf("the Allow on the earlier manifest granted %q", g.Words)
		}
	}
	again := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if again.ID == q.ID || !again.Pending() {
		t.Fatalf("the question about the new manifest: %+v", again)
	}
	if !slices.ContainsFunc(a.shownGrants(t, again.ID), func(g questionGrant) bool { return g.Action == grants.NotificationPostAction }) {
		t.Fatal("the new question does not list the new manifest's requests")
	}
}

// The list Allow would grant changes under one manifest revision, here by
// a server that OpenAbstractions stops running: the Allow grants nothing,
// and the person is asked again.
func TestChangedRequestListAsksAgain(t *testing.T) {
	local := true
	server := "host:local-server"
	requests := append(slices.Clone(allowRequests), allowRequest(grants.CompleteAction, server, "To write with you"))
	a := newAllowRun(t, nil)
	a.f.a.tierFacts.LocalServer = func(name string) bool { return local && name == "local-server" }
	_ = a.f.a.rights.policy.RegisterAction(grants.CompleteAction)
	program := filepath.Join(t.TempDir(), "editor.exe")
	writeAllowManifest(t, program, requests)
	for _, r := range requests {
		_ = a.f.a.rights.policy.RegisterAction(r.Action)
	}
	a.program = seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
	a.subject.Program = a.program
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if !slices.ContainsFunc(a.shownGrants(t, q.ID), func(g questionGrant) bool { return g.Action == grants.CompleteAction }) {
		t.Fatalf("the question does not list the model on this PC: %+v", a.shownGrants(t, q.ID))
	}
	local = false
	answer(t, a.f, q.ID, "keep")
	a.askedAgain(t, q.ID)
	if a.permitted(t, grants.CompleteAction, server) {
		t.Fatal("the Allow granted the model on a server OpenAbstractions no longer runs")
	}
}

// An app-written title a person could take for an integration's name shows
// as the program's file name, folded before it is compared; control and
// format characters leave the app's title and purpose sentence first.
func TestLookAlikeQuestionTitleShowsTheFileName(t *testing.T) {
	for _, c := range []struct{ title, shows string }{
		{"Editor Pro", "Editor Pro"},
		{"C l a u-d e", "editor"},
		{"\u0421laude", "editor"},
		{"ＣＯＤＥＸ", "editor"},
		{"Оpen Сode", "editor"},
	} {
		t.Run(c.shows+" "+c.title, func(t *testing.T) {
			a := newAllowRun(t, nil)
			program := filepath.Join(t.TempDir(), "editor.exe")
			writeAllowManifestTitled(t, program, c.title, []registration.RequestedPermission{
				allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick\u202e a\u0007 model"),
			})
			seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
			q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
			if q.Content == nil || q.Content.Slots["title"] != c.shows {
				t.Fatalf("the question about %q shows %+v", c.title, q.Content)
			}
			if purposes := q.Content.Slots["purposes"]; !strings.HasSuffix(purposes, ": To pick a model") {
				t.Fatalf("the purpose slot keeps control or format characters: %q", purposes)
			}
		})
	}
}

// An unregistered program titled like ComfyUI, an app of the catalogue
// data, shows its file name in the question.
func TestQuestionTitleLikeAnotherCatalogueAppShowsTheFileName(t *testing.T) {
	a := newAllowRun(t, nil)
	program := filepath.Join(t.TempDir(), "editor.exe")
	writeAllowManifestTitled(t, program, "Comfy-UI", []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model"),
	})
	seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
	if q := selfRegisteredQuestion(t, a.f, a.d, allowApp); q.Content == nil || q.Content.Slots["title"] != "editor" {
		t.Fatalf("the question shows %+v", q.Content)
	}
}

// A title that folds to another live app's title shows with the file name.
func TestQuestionTitleOfAnotherLiveAppShowsTheFileName(t *testing.T) {
	a := newAllowRun(t, nil)
	sketch := legacy.ApplicationDescriptor{Name: "sketch", Program: a.f.comfy.Program, Title: "Sketch Book", StartGuidance: "Open"}
	if r := a.d.register(a.ctx, a.f.comfy, sketch); r.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	program := filepath.Join(t.TempDir(), "editor.exe")
	writeAllowManifestTitled(t, program, "sketch-book", []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model"),
	})
	seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
	if q := selfRegisteredQuestion(t, a.f, a.d, allowApp); q.Content == nil || q.Content.Slots["title"] != "sketch-book (editor)" {
		t.Fatalf("the question shows %+v", q.Content)
	}
}

// After Allow the app's row on the Apps page reads Connected.
func TestAllowLeavesTheRowConnected(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	var row applications.ApplicationConnection
	waitDirectory(t, a.d, func() bool {
		page := a.d.observeConnections(a.ctx, a.f.panel, "", 0, func() error { return nil })
		for _, r := range page.Applications {
			if r.Application == allowApp {
				row = r
			}
		}
		return row.State == applications.ConnectionStateConnected
	})
	if row.State != applications.ConnectionStateConnected {
		t.Fatalf("the row after Allow: %+v", row)
	}
}
