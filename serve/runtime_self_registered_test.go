package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-asks/go/catalogue"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// selfRegisteredFixture is a directory decided by the answerer fixture's
// rights, with the runtime's defaults, the Panel as operator holding
// application.manage, and the self-registration question connected. state is
// the directory's state folder, which a restart opens again.
type selfRegisteredRun struct {
	f                     *answererFixture
	d                     *applicationDirectory
	k                     *selfRegisteredQuestions
	ctx                   context.Context // the test's own requests, bounded by its deadline
	life                  context.Context // the runtime's lifetime, without a deadline
	cancel                context.CancelFunc
	state                 string
	syntheticProgramImage bool
	// native attaches the applications@3 registry before the questions
	// connect, in the runtime's start order (enableApplicationV3, then
	// keepSelfRegisteredWithProgramReview).
	native bool
	// decode is the applications@3 decoder native attaches with; nil is
	// registration1459Decoder.
	decode applicationV3ManifestDecoder
}

func pendingProgramRegistration(t *testing.T, run *selfRegisteredRun, name string, source registration.Source) registration.Registration {
	t.Helper()
	run.syntheticProgramImage = true
	run.d.programKeepImage = registry3SyntheticKeepImage
	if run.d.v3 == nil {
		if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
			t.Fatal(err)
		}
	}
	candidate := registry3Candidate(t, name)
	candidate.Key, candidate.Spec.Program = run.f.comfy.Program, run.f.comfy.Program
	candidate.ProductName = "Captured provider"
	candidate.Source, candidate.State = source, registration.StatePendingApproval
	_, captured := registration1459File(t, name, candidate.Spec.Program, candidate.ProductName)
	captured.Source.FileKey = identity.ProgramKey(candidate.Spec.Program)
	if captured.Source.FileKey == "" {
		t.Fatal("fixture program identity unavailable")
	}
	out := run.d.publishProgramRegistration(run.ctx, "", true, candidate, &captured.Source, "operator")
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	candidate.Revision = out.Revision
	return candidate
}

func programRegistrationNow(d *applicationDirectory, key string) (registration.Registration, bool) {
	d.mu.Lock()
	defer d.unlock()
	if d.v3 == nil {
		return registration.Registration{}, false
	}
	v, ok := d.v3.programs[key]
	return v, ok
}

func programKeepQuestion(t *testing.T, run *selfRegisteredRun, key string) asks.Record {
	t.Helper()
	_, _, mark, ok := run.d.programSelfEntry(key)
	if ok && mark.Question == "" && run.d.askKeep != nil {
		// Registration asks nothing: the person's review in the Panel asks.
		if err := run.d.askKeep(selfRegisteredProgramName(key)); err != nil {
			t.Fatal("person review", err)
		}
		_, _, mark, ok = run.d.programSelfEntry(key)
	}
	if !ok || mark.Question == "" {
		t.Fatal("pending PROGRAM has no person question", key, mark)
	}
	q, found, err := run.f.a.book.ApplicationRecord(mark.Question)
	if err != nil || !found || !q.Pending() {
		t.Fatal("PROGRAM question unavailable", found, err, q)
	}
	return q
}

func TestProgramSelfRegistrationKeepsProviderOnlyWithCapturedPublisher(t *testing.T) {
	for _, source := range []registration.Source{registration.SourceOperator, registration.SourceSelfRegistration} {
		t.Run(source.String(), func(t *testing.T) {
			run := newSelfRegisteredRun(t)
			candidate := pendingProgramRegistration(t, run, "provider", source)
			q := programKeepQuestion(t, run, candidate.Key)
			if q.Key != asks.ConnectKey || q.About != selfRegisteredSlot(candidate.Spec.Program) || q.AskerProgram != "" ||
				q.Text != "Let Captured provider use OpenAbstractions? You can turn it off on the Apps page in OpenAbstractions." ||
				q.Publisher != "synthetic test provenance" || !q.PublisherTrusted || !slices.Equal(q.Options, []string{"keep", "not_now"}) {
				t.Fatalf("PROGRAM question lost captured source/person semantics: %+v", q)
			}
			run.f.enroll(t, run.f.answerer)
			if _, err := run.f.a.authorizeAnswerer(run.ctx, answerer{subject: run.f.answerer}, q, run.f.a.scope, "keep"); err == nil {
				t.Fatal("ordinary answerer may Keep a PROGRAM")
			}
			answer(t, run.f, q.ID, "keep")
			waitDirectory(t, run.d, func() bool {
				v, ok := programRegistrationNow(run.d, candidate.Key)
				return ok && v.State == registration.StateEnabled
			})
			run.d.mu.Lock()
			applications := len(run.d.descriptors)
			run.d.unlock()
			if applications != 0 {
				t.Fatal("provider-only Keep invented an application facet")
			}
		})
	}
}

func TestProgramSelfRegistrationRemoveBlocksOnlySelfRegistration(t *testing.T) {
	run := newSelfRegisteredRun(t)
	if err := run.f.a.rights.policy.RegisterAction(ActionProviderManage); err != nil {
		t.Fatal(err)
	}
	if err := run.f.a.rights.policy.Set(run.f.panel, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	q := programKeepQuestion(t, run, candidate.Key)
	answerEarlierRemove(t, run, q.ID, false, nil)
	waitDirectory(t, run.d, func() bool { _, ok := programRegistrationNow(run.d, candidate.Key); return !ok })
	read := run.f.a.rights.policy.ReadRule(run.f.comfy, ActionApplicationRegisterSelf, "account")
	if read.Record == nil || read.Record.Rule.Permit || read.Record.Why != "removed by the person from OpenAbstractions" {
		t.Fatalf("Remove lost actual PROGRAM block: %+v", read)
	}
	if run.d.keepProgramOwned(run.ctx, candidate.Key, candidate.Spec.Program, q.ID) {
		t.Fatal("removed PROGRAM consumed old Keep")
	}
	management := run.f.a.rights.policy.ReadRule(run.f.panel, ActionProviderManage, "account")
	if management.Record == nil || !management.Record.Rule.Permit {
		t.Fatal("Remove changed separately authorized operator management", management)
	}
}

// A question 0.9.0 left waiting, with Keep and Remove, is retired at the
// first start and asked again with Allow and Not now. Its Remove is never
// offered after the update, and the program stays registered and waiting.
func TestAnEarlierWaitingProgramQuestionIsAskedAgainInTheNewForm(t *testing.T) {
	run := newSelfRegisteredRun(t)
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	earlier := programKeepQuestion(t, run, candidate.Key)
	run.cancel()
	waitUnfollowed(t, run.k, earlier.ID)
	asEarlierQuestion(t, run.f.bookPath, earlier, earlier.Content.Slots["title"])
	// The Book withdraws a waiting record of a retired question as it reads
	// it; one it still holds has the 0.9.0 options.
	if read, found, err := run.f.a.book.ApplicationRecord(earlier.ID); err != nil || found && !slices.Equal(read.Options, []string{"keep", "remove"}) {
		t.Fatalf("the fixture is not the 0.9.0 question %+v %v", read, err)
	}
	run.start(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.k.resume()
	retired, found, err := run.f.a.book.ApplicationRecord(earlier.ID)
	if err != nil || found && (retired.Pending() || retired.Option != "") {
		t.Fatalf("the earlier question was not retired unanswered: %+v %v %v", retired, found, err)
	}
	if _, outcome, _ := run.f.a.book.AnswerApplication(earlier.ID, "remove"); outcome == "answered" {
		t.Fatal("the retired question still takes a Remove")
	}
	again := programKeepQuestion(t, run, candidate.Key)
	if again.ID == earlier.ID || !slices.Equal(again.Options, []string{"keep", "not_now"}) {
		t.Fatalf("the question was not asked again in the new form: %+v", again)
	}
	choices, _ := catalogue.QuestionPopupChoices(again.Key)
	if choices.Labels["keep"] != "Allow" || choices.Labels["not_now"] != "Not now" {
		t.Fatalf("the new question's buttons: %+v", choices.Labels)
	}
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StatePendingApproval {
		t.Fatal("the program did not stay registered and waiting", v, ok)
	}
}

// A stop between retiring the 0.9.0 question and asking the new one leaves
// the program with no waiting question; the next start asks it.
func TestAStopAfterRetiringTheEarlierQuestionAsksAtTheNextStart(t *testing.T) {
	run := newSelfRegisteredRun(t)
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	earlier := programKeepQuestion(t, run, candidate.Key)
	run.cancel()
	waitUnfollowed(t, run.k, earlier.ID)
	asEarlierQuestion(t, run.f.bookPath, earlier, earlier.Content.Slots["title"])
	if _, _, err := run.f.a.book.RetirePendingApplicationAuthorized(earlier.ID, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.k.resume()
	_, _, mark, ok := run.d.programSelfEntry(candidate.Key)
	if !ok || mark.Question == "" || mark.Question == earlier.ID {
		t.Fatalf("the start did not ask: %+v %v", mark, ok)
	}
	again, found, err := run.f.a.book.ApplicationRecord(mark.Question)
	if err != nil || !found || !again.Pending() || !slices.Equal(again.Options, []string{"keep", "not_now"}) {
		t.Fatalf("the question the start asked: %+v %v %v", again, found, err)
	}
}

func TestProgramSelfRegistrationRetainsOnlyCurrentAnswerAcrossRestart(t *testing.T) {
	run := newSelfRegisteredRun(t)
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	first := programKeepQuestion(t, run, candidate.Key)
	_, image, _, ok := run.d.programSelfEntry(candidate.Key)
	if !ok {
		t.Fatal("missing captured PROGRAM")
	}
	candidate.ProductName = "Replacement provider"
	replaced := run.d.publishProgramRegistration(run.ctx, candidate.Revision, false, candidate, &image, "operator")
	if replaced.Outcome != registration.OutcomeApplied || replaced.Revision == candidate.Revision {
		t.Fatal(replaced)
	}
	second := programKeepQuestion(t, run, candidate.Key)
	if first.ID == second.ID {
		t.Fatal("replacement reused earlier consent")
	}
	answer(t, run.f, first.ID, "keep")
	waitUnfollowed(t, run.k, first.ID)
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StatePendingApproval {
		t.Fatal("old answer confirmed replacement", v, ok)
	}
	run.cancel()
	waitUnfollowed(t, run.k, second.ID)
	answer(t, run.f, second.ID, "keep")
	run.start(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.k.resume()
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StateEnabled {
		t.Fatal("restart lost current retained Keep", v, ok)
	}
	if run.d.keepProgramOwned(run.ctx, candidate.Key, candidate.Spec.Program, first.ID) {
		t.Fatal("earlier occurrence acted after restart")
	}
}

// A pending program nobody asked about waits across a restart without a
// question (VISION 2026-10-06, amended 2026-11-10); the person's review asks
// once, and a later restart follows that same question.
func TestProgramSelfRegistrationUnaskedPendingWaitsAcrossRestart(t *testing.T) {
	run := newSelfRegisteredRun(t)
	run.d.askKeep = nil
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	if _, _, mark, ok := run.d.programSelfEntry(candidate.Key); !ok || mark.Question != "" {
		t.Fatal("fixture did not retain unasked custody", ok, mark)
	}
	run.start(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.k.resume()
	if _, _, mark, ok := run.d.programSelfEntry(candidate.Key); !ok || mark.Question != "" {
		t.Fatal("a restart asked about an unasked program", ok, mark)
	}
	first := programKeepQuestion(t, run, candidate.Key)
	run.k.resume()
	if second := programKeepQuestion(t, run, candidate.Key); second.ID != first.ID {
		t.Fatal("restart duplicated initial PROGRAM admission")
	}
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StatePendingApproval {
		t.Fatal("question admission changed pending intent", v, ok)
	}
}

func TestProgramSelfRegistrationExpiryKeepsPending(t *testing.T) {
	run := newSelfRegisteredRun(t)
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceOperator)
	first := programKeepQuestion(t, run, candidate.Key)
	if err := run.f.a.book.SetPendingLifetime(time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, found, err := run.f.a.book.ApplicationRecord(first.ID); err != nil || found {
		t.Fatal("question did not expire", found, err)
	}
	if _, outcome, err := run.f.a.book.AnswerApplication(first.ID, "keep"); err != nil || outcome != "unknown" {
		t.Fatal("expired occurrence accepted an answer", outcome, err)
	}
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StatePendingApproval {
		t.Fatal("expiry changed PROGRAM intent", v, ok)
	}
	// A restart asks again about the program whose question expired, with a
	// new question; the expired one stays gone. The Book's clock stays past
	// the first question's lifetime until the new question is written.
	run.k.resume()
	if err := run.f.a.book.SetPendingLifetime(asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	_, _, mark, ok := run.d.programSelfEntry(candidate.Key)
	if !ok || mark.Question == "" || mark.Question == first.ID {
		t.Fatal("resume did not ask again about the expired program question", ok, mark)
	}
	if q, found, err := run.f.a.book.ApplicationRecord(mark.Question); err != nil || !found || !q.Pending() {
		t.Fatal("the question asked again is not pending", found, err)
	}
	if _, found, err := run.f.a.book.ApplicationRecord(first.ID); err != nil || found {
		t.Fatal("resume revived the expired question", found, err)
	}
	if v, ok := programRegistrationNow(run.d, candidate.Key); !ok || v.State != registration.StatePendingApproval {
		t.Fatal("asking again changed PROGRAM intent", v, ok)
	}
}

func selfRegisteredFixture(t *testing.T) (*answererFixture, *applicationDirectory, context.Context) {
	run := newSelfRegisteredRun(t)
	return run.f, run.d, run.ctx
}

func newSelfRegisteredRun(t *testing.T) *selfRegisteredRun {
	t.Helper()
	return newSelfRegisteredRunWith(t, false)
}

func newSelfRegisteredRunWith(t *testing.T, native bool) *selfRegisteredRun {
	t.Helper()
	f := newAnswererFixture(t)
	policy := f.a.rights.policy
	for _, action := range []string{ActionApplicationRegisterSelf, ActionApplicationManage} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.ConfigureDefaults(f.answerer.Account, f.a.rights.accountDefaults(), defaultExcluded); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.panel, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	run := &selfRegisteredRun{f: f, state: t.TempDir(), native: native}
	run.start(t)
	return run
}

// start opens the directory from its state folder and connects the questions,
// as a runtime start does; an earlier start's followers stop first.
func (run *selfRegisteredRun) start(t *testing.T) {
	t.Helper()
	if run.cancel != nil {
		run.cancel()
	}
	f := run.f
	d, err := openTestApplications(run.state, f.answerer.Account, func(ctx context.Context, s rwire.Subject, action, resource string) (bool, error) {
		return fixtureDecision(f.a.rights.decide(ctx, s, action, resource).Outcome)
	})
	if err != nil {
		t.Fatal(err)
	}
	run.ctx, run.cancel = context.WithCancel(context.Background()) // the runtime's lifetime has no deadline
	t.Cleanup(run.cancel)
	run.d = d
	if run.syntheticProgramImage {
		d.programKeepImage = registry3SyntheticKeepImage
	}
	if run.native {
		decode := run.decode
		if decode == nil {
			decode = registration1459Decoder
		}
		if err := d.attachApplicationV3(run.ctx, decode); err != nil {
			t.Fatal(err)
		}
	}
	run.k = f.a.keepSelfRegistered(run.ctx, d)
	// An answer still being carried out writes in the state folder, which the
	// test removes next.
	k, cancel := run.k, run.cancel
	t.Cleanup(func() {
		cancel()
		k.work.Wait()
		// A program review attached to these questions writes there too.
		k.programReview.stop()
	})
	// The runtime above lives without a deadline. The test's own calls are
	// requests, which carry their caller's.
	run.life = run.ctx
	if inSynctestBubble() {
		return // the bubble's clock moves without a busy computer's delays
	}
	requests, end := testWaitContext(t, run.ctx)
	t.Cleanup(end)
	run.ctx = requests
}

// inSynctestBubble reports a synctest bubble, whose clock starts at midnight
// UTC on 1 January 2000 and where t.Deadline may not be called.
func inSynctestBubble() bool { return time.Now().UTC().Year() < 2001 }

// restart stops the runtime's question followers and starts it again from
// the same state folder and Book, in the runtime's start order.
func (run *selfRegisteredRun) restart(t *testing.T, followed ...string) {
	t.Helper()
	run.cancel()
	for _, id := range followed {
		waitUnfollowed(t, run.k, id)
	}
	run.start(t)
}

// keepIfWaiting answers Keep for name while its unsigned image waits for the
// person's review; a registered entry needs nothing.
func keepIfWaiting(t *testing.T, f *answererFixture, d *applicationDirectory, name string) {
	t.Helper()
	if _, _, waiting := (&selfRegisteredQuestions{d: d}).selfEntry(name); !waiting {
		return
	}
	answer(t, f, selfRegisteredQuestion(t, f, d, name).ID, "keep")
	waitDirectory(t, d, func() bool {
		registered, unconfirmed := unconfirmedNow(d, name)
		return registered && !unconfirmed
	})
}

// selfRegisteredQuestion is the pending question recorded for name's current
// registration.
func selfRegisteredQuestion(t *testing.T, f *answererFixture, d *applicationDirectory, name string) asks.Record {
	t.Helper()
	// Read the question through the same PROGRAM/legacy routing owner used by
	// the runtime, including application facets of a shared PROGRAM.
	owner := &selfRegisteredQuestions{d: d}
	_, mark, ok := owner.selfEntry(name)
	if ok && mark.Question == "" && d.askKeep != nil {
		// Registration asks nothing: the person's action in Apps asks
		// (AskConfirmation).
		if err := d.askKeep(name); err != nil {
			t.Fatalf("person action in Apps for %s: %v", name, err)
		}
		_, mark, ok = owner.selfEntry(name)
	}
	if !ok || mark.Question == "" {
		t.Fatalf("no question recorded for %s", name)
	}
	record, found, err := f.a.book.ApplicationRecord(mark.Question)
	if err != nil || !found || !record.Pending() {
		t.Fatalf("question about %s: found=%t %v %+v", name, found, err, record)
	}
	return record
}

func unconfirmedNow(d *applicationDirectory, name string) (registered, unconfirmed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, registered = d.descriptors[name]
	_, unconfirmed = d.unconfirmed[name]
	return registered, unconfirmed
}

// waitDirectory waits for want to hold, woken by each directory change,
// until the test's wait deadline.
func waitDirectory(t *testing.T, d *applicationDirectory, want func() bool) {
	t.Helper()
	deadline := testWait(t)
	for !want() {
		d.mu.Lock()
		changed := d.changed
		d.mu.Unlock()
		if want() {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("the directory did not reach the expected state")
		}
	}
}

// waitUnfollowed waits until no goroutine follows the question id.
func waitUnfollowed(t *testing.T, k *selfRegisteredQuestions, id string) {
	t.Helper()
	deadline := testWaitDeadline(t)
	for k.followed(id) {
		if time.Now().After(deadline) {
			t.Fatal("the question is still followed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func answer(t *testing.T, f *answererFixture, id, option string) {
	t.Helper()
	if _, outcome, err := f.a.book.AnswerApplication(id, option); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
}

// answerEarlierRemove is a Remove the person answered in 0.9.0 on question
// id, Keep and Remove, that 0.9.0 had not carried out when the update came.
// The run stops, the Book holds the answered 0.9.0 record, and the run
// starts again as the update's first start: the registrations attach, setup
// binds what the start binds, and the questions resume. With deferRemovals
// the start holds program removals until the host profile is ready.
func answerEarlierRemove(t *testing.T, run *selfRegisteredRun, id string, deferRemovals bool, setup func(*applicationDirectory)) {
	t.Helper()
	record, found, err := run.f.a.book.ApplicationRecord(id)
	if err != nil || !found || !record.Pending() || record.Content == nil {
		t.Fatal("the waiting question", record, found, err)
	}
	run.cancel()
	waitUnfollowed(t, run.k, id)
	run.k.work.Wait()
	// The Book withdraws a waiting record of a retired question as it reads
	// it. The record 0.9.0 left is answered: the answer is recorded first,
	// then the record takes the 0.9.0 form with its Remove.
	answer(t, run.f, id, "keep")
	asEarlierQuestion(t, run.f.bookPath, record, record.Content.Slots["title"])
	asEarlierOption(t, run.f.bookPath, id, "keep", "remove")
	if read, found, err := run.f.a.book.ApplicationRecord(id); err != nil || !found || read.Option != "remove" || read.Key != asks.SelfRegisteredKey {
		t.Fatalf("the fixture is not the answered 0.9.0 Remove: %+v %t %v", read, found, err)
	}
	f := run.f
	d, err := openTestApplications(run.state, f.answerer.Account, func(ctx context.Context, s rwire.Subject, action, resource string) (bool, error) {
		return fixtureDecision(f.a.rights.decide(ctx, s, action, resource).Outcome)
	})
	if err != nil {
		t.Fatal(err)
	}
	run.ctx, run.cancel = context.WithCancel(context.Background()) // the runtime's lifetime has no deadline
	t.Cleanup(run.cancel)
	run.d = d
	if run.syntheticProgramImage {
		d.programKeepImage = registry3SyntheticKeepImage
	}
	if err := d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(d)
	}
	run.k = f.a.keepSelfRegisteredWithProgramReview(run.ctx, d, nil, deferRemovals)
	run.k.resume()
	k, cancel := run.k, run.cancel
	t.Cleanup(func() {
		cancel()
		k.work.Wait()
	})
}

// asEarlierOption rewrites the answered record id in the Book at path as
// 0.9.0 and .48 wrote it: its option from option to earlier, an option that
// form offered, no yes for a Remove, and its content with the program and
// title slots alone, as the 0.9.0 account history in
// testdata/account-history-090 holds them. The Book's own encoding stays.
func asEarlierOption(t *testing.T, path, id, option, earlier string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(raw, []byte(`"id":"`+id+`"`))
	if start < 0 {
		t.Fatal("the Book does not hold the question")
	}
	end := len(raw)
	if next := bytes.Index(raw[start+1:], []byte(`"id":"`)); next >= 0 {
		end = start + 1 + next
	}
	span := bytes.Clone(raw[start:end])
	from := []byte(`"option":"` + option + `"`)
	if !bytes.Contains(span, from) {
		t.Fatalf("the record is not answered %s", option)
	}
	span = bytes.Replace(span, from, []byte(`"option":"`+earlier+`"`), 1)
	if earlier == "remove" {
		span = bytes.Replace(span, []byte(`"yes":true,`), nil, 1)
	}
	slots := regexp.MustCompile(`"Slots":\{[^}]*\}`)
	found := slots.Find(span)
	if found == nil {
		t.Fatal("the record has no slots")
	}
	var read map[string]string
	if err := json.Unmarshal(bytes.TrimPrefix(found, []byte(`"Slots":`)), &read); err != nil {
		t.Fatal(err)
	}
	kept, err := json.Marshal(map[string]string{"program": read["program"], "title": read["title"]})
	if err != nil {
		t.Fatal(err)
	}
	span = bytes.Replace(span, found, append([]byte(`"Slots":`), kept...), 1)
	raw = append(append(append([]byte{}, raw[:start]...), span...), raw[end:]...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A title that reads as OpenAbstractions is refused whether the app registers
// itself or an operator registers it (appservice.ReservedApplicationTitle).
func TestReservedTitlesAreRefusedOnBothRegistrationPaths(t *testing.T) {
	f, d, ctx := selfRegisteredFixture(t)
	helper := wire.ApplicationDescriptor{Name: "helper", Program: f.comfy.Program, Title: "OpenAbstractions Helper", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, helper); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
		t.Fatal("register_self took a reserved title", r)
	}
	if r := d.register(ctx, f.panel, helper); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
		t.Fatal("Register took a reserved title", r)
	}
	// An integration's product title belongs to its own name and image only.
	for _, stranger := range []wire.ApplicationDescriptor{
		{Name: "stranger", Program: f.comfy.Program, Title: "OpenAbstractions for Claude", StartGuidance: "Open"},
		{Name: "oa-claude-integration", Program: f.comfy.Program, Title: "OpenAbstractions for Claude", StartGuidance: "Open"},
	} {
		if r := d.register(ctx, f.panel, stranger); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
			t.Fatal("a stranger took an integration's title", stranger.Name, r)
		}
	}
}

// An integration's product title shows only for a helper image the Panel's
// vouched-image test admits.
func TestIntegrationTitleNeedsAVouchedImage(t *testing.T) {
	f, d, ctx := selfRegisteredFixture(t)
	saved := integrationImageVouched
	integrationImageVouched = func(string) bool { return false }
	t.Cleanup(func() { integrationImageVouched = saved })
	leaf := "oa-claude-integration" + filepath.Ext(f.comfy.Program)
	helper := wire.ApplicationDescriptor{Name: "oa-claude-integration", Program: filepath.Join(filepath.Dir(f.comfy.Program), leaf), Title: "OpenAbstractions for Claude", StartGuidance: "Open"}
	if r := d.register(ctx, f.panel, helper); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "title" {
		t.Fatal("an image nothing vouches for took the integration's title", r)
	}
}

// fixtureDecision answers as the runtime's adapter does: an unavailable
// policy is an error, so the directory answers unavailable.
func fixtureDecision(outcome rwire.DecisionOutcome) (bool, error) {
	if outcome == rwire.DecisionOutcomeUnavailable {
		return false, errors.New("applications: policy unavailable")
	}
	return outcome == rwire.DecisionOutcomePermitted, nil
}
