package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// A pending program registration, including a legacy application registered
// under the account-wide default (rights RIGHTS-R22), stays unconfirmed
// until the person answers the runtime's own question about it,
// asks.SelfRegisteredKey, in the native prompt:
//   - Keep marks the entry confirmed;
//   - Remove removes the current pending PROGRAM (or the legacy unconfirmed
//     entries) and blocks that program from registering itself again;
//   - closing the prompt or its expiry answers nothing.
//
// Registration asks nothing (VISION 2026-10-06, amended 2026-11-10): the
// question is asked only on a person's action, when the person acts on the
// entry in Apps or presses Connect for it in the Catalog (AskConfirmation),
// reviews a pending program in the Panel, or an operator program registers a
// program for the person's Setup. Once asked, a Keep stays asked: a runtime
// start finds the entry still pending with its question expired or gone, and
// asks again. Each registration has
// its own question: the directory records the question's id with the entry,
// and only an answer to that question acts on it, so an answer to an earlier
// registration's question never confirms or removes a later one. The question
// names the program by the path the registration bound and shows the
// publisher from the captured program image or legacy registering connection.
// Only the person answers it:
// it vouches for app-written title text, and the answerer check admits
// nothing but first-use permission questions (asks ASK-R11).

// selfRegisteredWhy is the reason on the Block a Remove writes.
const selfRegisteredWhy = "removed by the person when it added itself"

// selfRegisteredQuestions admits and follows the questions for one runtime.
type selfRegisteredQuestions struct {
	// work counts the goroutines that follow and carry out answers. Each ends
	// with ctx; a caller that removes the state folder waits for them.
	work          sync.WaitGroup
	programReview *shippedProgramReview
	a             *runtimeAsks
	d             *applicationDirectory
	ctx           context.Context
	// following holds the ids whose decision a goroutine waits for, so a
	// question is followed once however often it is asked again.
	mu        sync.Mutex
	following map[string]bool
	removing  map[string]bool

	programRemovalReady atomic.Bool
}

func selfRegistrationScope(runtimeScope, revision string) string {
	sum := sha256.Sum256([]byte(runtimeScope + "\x00self-registration\x00" + revision))
	return "self-registration:" + hex.EncodeToString(sum[:])
}

// keepSelfRegistered connects the directory's self-registrations to the
// person's question and resumes following the questions a restart left.
func (a *runtimeAsks) keepSelfRegistered(ctx context.Context, d *applicationDirectory) *selfRegisteredQuestions {
	k := a.keepSelfRegisteredWithProgramReview(ctx, d, nil, false)
	if k != nil {
		k.resume()
	}
	return k
}

func (a *runtimeAsks) keepSelfRegisteredWithProgramReview(ctx context.Context, d *applicationDirectory, review *shippedProgramReview, deferProgramRemovals bool) *selfRegisteredQuestions {
	if a == nil || d == nil {
		return nil
	}
	k := &selfRegisteredQuestions{a: a, d: d, ctx: ctx, programReview: review, following: map[string]bool{}, removing: map[string]bool{}}
	k.programRemovalReady.Store(!deferProgramRemovals)
	a.retireKeepQuestions(d)
	d.askKeep = k.ask
	d.retireKeepQuestion = func(id string) error {
		_, _, err := a.book.RetirePendingApplicationAuthorized(id, func() error { return nil })
		return err
	}
	d.questionRecord = a.book.ApplicationRecord
	d.askKeepForReview = k.askReviewedProgram
	d.keepConnected = k.keepConnected
	d.connectAllowed = k.grantConnect
	a.keepAgentEnrollments(ctx, d)
	return k
}

// retireKeepQuestions retires the open Keep questions of the entries the
// directory registered at open, with no synthesized answer; an answered one
// stays readable in the history.
func (a *runtimeAsks) retireKeepQuestions(d *applicationDirectory) {
	d.mu.Lock()
	retired := d.keepRetired
	d.keepRetired = nil
	d.unlock()
	for _, id := range retired {
		if _, _, err := a.book.RetirePendingApplicationAuthorized(id, func() error { return nil }); err != nil {
			a.report(fmt.Errorf("asks: retiring the Keep question %s: %w", id, err))
		}
	}
}

// selfRegisteredRequestKey is a fresh request key for one question: each
// registration, and each question asked again after one expired, is its own
// admission.
func selfRegisteredRequestKey() (string, error) {
	var raw [20]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "self-registered:" + hex.EncodeToString(raw[:]), nil
}

// selfRegisteredSlot bounds one line of text to the question's slot bound;
// a longer one keeps its end, where a path keeps its file name.
// questionListsRequests reports whether record is an app's question that
// listed requests: the connect question with a requests slot, or the
// earlier question that always listed them.
func questionListsRequests(record asks.Record) bool {
	if record.Key == asks.ConnectKey {
		return record.Content != nil && record.Content.Slots["requests"] != ""
	}
	return record.Key == asks.SelfRegisteredKey
}

func selfRegisteredSlot(text string) string {
	text = appservice.CleanTitleText(text)
	if utf8.RuneCountInString(text) <= 200 {
		return text
	}
	runes := []rune(text)
	return "…" + string(runes[len(runes)-199:])
}

// selfRegisteredTitle is the title the question names: the registered title
// on one line, shortened to the question's slot bound. A title is a display
// name: an empty or path-like one reads as the program's file name without
// its extension.
func selfRegisteredTitle(v wire.ApplicationDescriptor) string {
	title := appservice.CleanTitleText(v.Title)
	if title == "" {
		title = v.Name
	}
	if title == "" || strings.ContainsAny(title, `\/`) {
		program := v.Program
		if program == "" {
			program = title
		}
		title = programFileStem(program)
	}
	if utf8.RuneCountInString(title) > 200 {
		runes := []rune(title)
		title = string(runes[:199]) + "…"
	}
	return title
}

// questionTitle is the title name's question shows: its registered title,
// or its program's file name when the title could be taken for
// OpenAbstractions, for another live app or for an integration.
func (d *applicationDirectory) questionTitle(ctx context.Context, name string, v wire.ApplicationDescriptor, program string) string {
	title := selfRegisteredTitle(v)
	others := catalogueTitles(name)
	d.refreshPublisher(v)
	shown := ""
	if d.lockRead(ctx) {
		shown = d.titledDisplayLocked(v)
		for other, e := range d.descriptors {
			// A program's own other titles count only for a shared
			// interpreter, which runs scripts that are not one app.
			if other != name && (!identity.SameSubjectProgram(e.Program, program) || identity.ScriptHostProgram(program, identity.Code{})) {
				others = append(others, e.Title)
			}
		}
		d.mu.RUnlock()
	}
	if appservice.LookAlikeTitle(title, others...) {
		log.Printf("applications: the title of %s could be taken for another name, so its question shows the program's file name", name)
		return programFallbackTitle(program, others)
	}
	if shown != "" && shown != v.Title {
		return shown
	}
	return title
}

// catalogueTitles are the titles of the apps the catalogue data names: the
// integration catalogue compiled into this runtime and the integrations
// release table, which Setup's installed copy supplies and the build's own
// copy replaces when that cannot be read. The title of name's own entry is
// left out only when name is protected: then only a program this runtime
// trusts holds the name, and the app's question keeps its title.
func catalogueTitles(name string) []string {
	own := protectedName(name)
	mine := func(app string) bool { return own && strings.EqualFold(app, strings.TrimSpace(name)) }
	var titles []string
	for _, e := range integrations.All() {
		if !mine(e.Name) {
			titles = append(titles, e.Title)
		}
	}
	_, table := releases.Table()
	for _, r := range table {
		if !mine(r.App) {
			titles = append(titles, r.Title)
		}
	}
	return titles
}

// programFallbackTitle is the program's file name without its extension or,
// when that name could be taken for another too, its file name with the
// extension and "(not registered)".
func programFallbackTitle(program string, others []string) string {
	if stem := programFileStem(program); !appservice.LookAlikeTitle(stem, others...) {
		return stem
	}
	return program[strings.LastIndexAny(program, `\/`)+1:] + " (not registered)"
}

// programFileStem is a program path's file name without its extension.
func programFileStem(program string) string {
	name := program[strings.LastIndexAny(program, `\/`)+1:]
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	return name
}

// selfRegisteredQuestionRaised runs after an enrollment question about name
// is raised and before the entry records it; tests write the entry there as
// a racing act.
var selfRegisteredQuestionRaised = func(name, question string) {}

// errSelfRegisteredEntryChanged is an ask whose entry another act wrote
// while it was asked about.
var errSelfRegisteredEntryChanged = errors.New("asks: the self-registered entry changed while it was asked about")

// ask makes sure the person is asked about the unconfirmed entry name: the
// question recorded for its registration is followed while pending and
// applied when answered; with none, or one that expired, a new question is
// admitted and recorded with the entry.
func (k *selfRegisteredQuestions) ask(name string) error {
	return k.askWithReview(k.ctx, name, nil)
}

func (k *selfRegisteredQuestions) askReviewedProgram(ctx context.Context, target programReviewQuestion) error {
	return k.askWithReview(ctx, selfRegisteredProgramName(target.key), &target)
}

func (k *selfRegisteredQuestions) askWithReview(ctx context.Context, name string, review *programReviewQuestion) error {
	name = k.selfName(name)
	readCtx := context.Background()
	if review != nil {
		readCtx = ctx
	}
	v, mark, ok := k.selfEntryForReview(readCtx, name, review)
	if !ok {
		if review != nil {
			return errors.New("asks: reviewed program is no longer current")
		}
		return nil
	}
	if strings.HasPrefix(name, selfRegisteredProgramPrefix) {
		if owned, err := k.programReview.reviewRegistered(ctx, strings.TrimPrefix(name, selfRegisteredProgramPrefix), mark.registrationRevision()); owned || err != nil {
			return err
		}
	}
	if strings.HasPrefix(name, selfRegisteredProgramPrefix) && k.programReview.captures(strings.TrimPrefix(name, selfRegisteredProgramPrefix), mark.registrationRevision()) {
		if review != nil {
			return errors.New("asks: grouped program review is pending admission")
		}
		return nil
	}
	if review != nil && !k.d.ordinaryProgramReviewCurrent(ctx, *review) {
		return errors.New("asks: reviewed program no longer accepts an ordinary question")
	}
	if _, again := ctx.Value(askAgainKey{}).(bool); mark.Question != "" && !again {
		record, found, err := k.a.book.ApplicationRecord(mark.Question)
		if err != nil {
			return err
		}
		if found && record.Pending() {
			if mark.Removing {
				return errors.New("asks: Remove intent has no retained Remove answer")
			}
			k.follow(record.ID, name, mark.boundProgram(v))
			return nil
		}
		if found {
			if review != nil {
				return errors.New("asks: the reviewed program's question already has an answer")
			}
			if mark.Removing && record.Option != "remove" {
				return errors.New("asks: Remove intent has no retained Remove answer")
			}
			// Not now leaves the app waiting: apply records it, a new
			// registration asks nothing, and Turn on is the person's next
			// answer.
			k.apply(record, name, mark.boundProgram(v))
			return nil
		}
	}
	if mark.Removing {
		return errors.New("asks: retained Remove answer unavailable")
	}
	if review == nil {
		if held, ok := k.d.notNowFor(readCtx, name, mark.boundProgram(v)); ok {
			// Not now holds for the app and its program whatever its
			// manifest; Turn on is the person's next answer.
			log.Printf("applications: %s registered again after Not now (%s); no question until Turn on", name, held.Question)
			// The new registration names the Not now answer it waits on.
			if held.Question != "" {
				k.setQuestion(name, mark.boundProgram(v), held.Question, mark.registrationRevision())
			}
			return nil
		}
	}
	if review != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if review == nil && !strings.HasPrefix(name, selfRegisteredProgramPrefix) {
		// The person allowed this registration in the connect question
		// that held it for its name: that answer is the entry's answer.
		if joined, ok := k.a.joinedConnect(readCtx, k.d, mark.boundProgram(v), name, k.d.manifestDigest(readCtx, name)); ok && k.joinConnect(readCtx, joined, name, mark.boundProgram(v), mark.registrationRevision()) {
			return nil
		}
	}
	requestKey, err := selfRegisteredRequestKey()
	if err != nil {
		return err
	}
	title := k.d.questionTitle(readCtx, name, v, mark.boundProgram(v))
	slots := map[string]string{"program": selfRegisteredSlot(mark.boundProgram(v)), "title": title}
	slots["requests"], slots["purposes"] = "", ""
	key := asks.ConnectKey
	grantDigest := ""
	grantEntry := questionGrantsEntry{App: name, Revision: mark.registrationRevision()}
	if key, program := strings.CutPrefix(name, selfRegisteredProgramPrefix); program {
		grantEntry.Program = key
		grantEntry.App, _ = k.d.programApplication(readCtx, key)
	}
	slots["name"] = selfRegisteredSlot(grantEntry.App)
	if list, ok := k.d.currentQuestionGrants(readCtx, grantEntry.App, k.a.tierFacts); grantEntry.App != "" && ok {
		// The question shows the list Allow grants, kept under its digest.
		if len(list) != 0 {
			slots["requests"], slots["purposes"] = questionGrantWords(list, title)
			raw, digest := encodeQuestionGrants(list)
			if err := k.d.storeQuestionGrants(raw, digest); err != nil {
				log.Printf("applications: the request list of %s could not be kept, so Allow on its question grants nothing: %v", name, err)
			} else {
				grantDigest = digest
				grantEntry.FileKey, grantEntry.Image = k.d.questionProgramFile(readCtx, grantEntry.App)
				if grantEntry.FileKey == "" || grantEntry.Image == "" {
					// Without the program's file Allow could not be bound to it.
					log.Printf("applications: the program file of %s does not read, so Allow on its question grants nothing", name)
					grantDigest = ""
				}
			}
		}
	} else if requests, purposes := k.d.selfRegisteredRequests(readCtx, name, title); requests != "" {
		slots["requests"], slots["purposes"] = requests, purposes
	}
	via := listen.Seen{Why: "admitted by the runtime after a program registered itself"}
	if strings.HasPrefix(name, selfRegisteredProgramPrefix) {
		via.Why = "admitted by the runtime for the current pending program registration"
	}
	scope := k.a.scope
	if revision := mark.registrationRevision(); revision != "" {
		scope = selfRegistrationScope(k.a.scope, revision)
	}
	record, outcome, err := k.a.book.AskApplicationFrom(scope, k.a.display, requestKey, key, slots, via, mark.publisher())
	if err != nil {
		return err
	}
	if outcome != "pending" {
		return fmt.Errorf("asks: self-registration question %s", outcome)
	}
	pinned := false
	if review != nil {
		pinned = k.d.setProgramQuestionForReview(ctx, review.key, mark.boundProgram(v), record.ID, review.revision, review)
	} else {
		pinned = k.setQuestion(name, mark.boundProgram(v), record.ID, mark.registrationRevision())
	}
	if !pinned {
		// Another act wrote the entry meanwhile, as the person's Connect
		// does: the question it raised closes unanswered, and no popup stays.
		if _, _, err := k.a.book.RetirePendingApplicationAuthorized(record.ID, func() error { return nil }); err != nil {
			log.Printf("asks: the question %s about %s, whose entry changed, stays open: %v", record.ID, name, err)
		}
		return errSelfRegisteredEntryChanged
	}
	if grantDigest != "" {
		grantEntry.Digest = grantDigest
		if err := k.d.changeQuestionGrants(ctx, record.ID, func(questionGrantsEntry, bool) *questionGrantsEntry { return &grantEntry }); err != nil {
			log.Printf("applications: the request list of question %s could not be recorded, so its Allow grants nothing: %v", record.ID, err)
		}
	}
	k.follow(record.ID, name, mark.boundProgram(v))
	return nil
}

// resume follows the question recorded for each unconfirmed entry after a
// restart, and applies an answer given while the runtime was stopped. Only
// the recorded question is read: an earlier registration's answered question
// never acts again. A recorded question that expired, or that the Book no
// longer holds, is asked again: the person's action that raised it still
// waits for an answer, and a restart or an upgrade never drops it.
func (k *selfRegisteredQuestions) resume() {
	k.resumeQuestions(false)
	k.finishAllowedAtStart()
}

func (k *selfRegisteredQuestions) resumeQuestions(programRemovalsOnly bool) {
	for name, mark := range k.selfEntries() {
		if programRemovalsOnly && !strings.HasPrefix(name, selfRegisteredProgramPrefix) {
			continue
		}
		if strings.HasPrefix(name, selfRegisteredProgramPrefix) && k.programReview.captures(strings.TrimPrefix(name, selfRegisteredProgramPrefix), mark.registrationRevision()) {
			continue
		}
		if mark.Question == "" {
			// Nobody asked about it yet: it waits for the person's action in
			// Apps, and a restart asks nothing.
			continue
		}
		v, _, ok := k.selfEntry(name)
		if !ok {
			continue
		}
		record, found, err := k.a.book.ApplicationRecord(mark.Question)
		if err != nil {
			continue
		}
		if programRemovalsOnly {
			if found && !record.Pending() && record.Option == "remove" {
				k.apply(record, name, mark.boundProgram(v))
			}
			continue
		}
		if !found {
			if !mark.Removing {
				if err := k.ask(name); err != nil {
					k.a.report(fmt.Errorf("asks: asking again about %s after a restart: %w", name, err))
				}
			}
			continue
		}
		if mark.Removing && (record.Pending() || record.Option != "remove" || !asks.IsSelfRegistered(record.Key)) {
			continue
		}
		if record.Pending() && slices.Contains(record.Options, "remove") {
			k.askInNewForm(record, name)
		} else if record.Pending() {
			k.follow(record.ID, name, mark.boundProgram(v))
		} else {
			k.apply(record, name, mark.boundProgram(v))
		}
	}
}

// askInNewForm retires a waiting question an earlier version asked, whose
// options were Keep and Remove, and asks the app's question again with Allow
// and Not now. The person never sees a Remove under the Not now button.
func (k *selfRegisteredQuestions) askInNewForm(record asks.Record, name string) {
	if _, _, err := k.a.book.RetirePendingApplicationAuthorized(record.ID, func() error { return nil }); err != nil {
		k.a.report(fmt.Errorf("asks: retiring the earlier question %s about %s: %w", record.ID, name, err))
		return
	}
	log.Printf("applications: question %s about %s was asked by an earlier version; it is retired and asked again", record.ID, name)
	if err := k.askWithReview(context.WithValue(k.ctx, askAgainKey{}, true), name, nil); err != nil {
		k.a.report(fmt.Errorf("asks: asking again about %s after an earlier version's question: %w", name, err))
	}
}

func (k *selfRegisteredQuestions) resumeProgramRemovals() {
	if k != nil && k.programRemovalReady.CompareAndSwap(false, true) {
		k.resumeQuestions(true)
	}
}

func (k *selfRegisteredQuestions) resumeProgramRemovalsAfter(adopted <-chan struct{}, live func() bool) {
	if k == nil {
		return
	}
	if adopted == nil {
		k.resumeProgramRemovals()
		return
	}
	resume := func() {
		if k.ctx.Err() == nil && live() {
			k.resumeProgramRemovals()
		}
	}
	select {
	case <-adopted:
		resume()
	default:
		k.work.Go(func() {
			select {
			case <-k.ctx.Done():
			case <-adopted:
				resume()
			}
		})
	}
}

// follow waits, in the background, for the question id to be decided, and
// applies a Keep or Remove answer. An expired or retired question changes
// nothing. A question already followed is not followed twice.
func (k *selfRegisteredQuestions) follow(id, name, program string) {
	k.mu.Lock()
	if k.following[id] {
		k.mu.Unlock()
		return
	}
	k.following[id] = true
	k.mu.Unlock()
	decided := k.a.book.Decided(id)
	k.work.Go(func() {
		defer func() {
			k.mu.Lock()
			delete(k.following, id)
			k.mu.Unlock()
		}()
		select {
		case <-k.ctx.Done():
			return
		case <-decided:
		}
		record, found, err := k.a.book.ApplicationRecord(id)
		if err != nil {
			k.a.report(fmt.Errorf("asks: reading the self-registration answer: %w", err))
			return
		}
		if found {
			k.apply(record, name, program)
		}
	})
}

// followed reports whether a goroutine waits for the question id.
func (k *selfRegisteredQuestions) followed(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.following[id]
}

// apply carries out one answered question, when it is the question of the
// entry's current registration.
func (k *selfRegisteredQuestions) apply(record asks.Record, name, program string) {
	if !asks.IsSelfRegistered(record.Key) || record.Pending() {
		return
	}
	switch record.Option {
	case "keep":
		entry, listed := k.d.readQuestionGrants(record.ID)
		listed = listed && !entry.Done && questionListsRequests(record) && entry.questionFor(name)
		if listed && !k.questionGrantsCurrent(entry) {
			k.askAgainForChangedGrants(record, name)
			return
		}
		if listed {
			if err := k.questionShowedItsList(record, entry); err != nil {
				log.Printf("applications: question %s does not match its recorded list (%v)", record.ID, err)
				k.askAgainForChangedGrants(record, name)
				return
			}
		}
		if !listed && questionListsRequests(record) && record.Content != nil && record.Content.Slots["requests"] != "" {
			if _, recorded := k.d.readQuestionGrants(record.ID); !recorded {
				log.Printf("applications: question %s has no recorded list", record.ID)
				k.askAgainForChangedGrants(record, name)
				return
			}
		}
		if !k.keepOwned(name, program, record.ID) {
			k.a.report(fmt.Errorf("asks: the Keep answer %s is not the question of %s's current registration", record.ID, name))
			return
		}
		if listed {
			k.grantAllowed(record, entry)
		}
	case "not_now":
		k.d.rememberNotNow(k.ctx, name, program, record.ID, record.Answered)
	case "remove":
		if err := k.removeOwned(name, program, record, func() error { return k.blockRegisterSelf(name, program) }); err != nil {
			k.a.report(fmt.Errorf("asks: applying the current Remove answer %s: %w", record.ID, err))
		}
	}
}

// blockRegisterSelf writes a Block on application.register_self for program,
// so the program does not register itself straight back.
func (r *runtimeRights) blockRegisterSelf(program string) error {
	return r.blockRegisterSelfBecause(program, selfRegisteredWhy)
}

// removedBlockWhys are the reasons a person's Remove wrote on a program's
// register_self Block before removal records existed.
var removedBlockWhys = []string{selfRegisteredWhy, "removed by the person from OpenAbstractions"}

// dropRemovedBlock removes the register_self Block a person's Remove wrote
// on program, so the person's Connect brings the app back. A Block with any
// other reason stays.
func (r *runtimeRights) dropRemovedBlock(program string) error {
	subject := rwire.Subject{Account: r.owner, Program: program}
	read := r.policy.ReadRule(subject, ActionApplicationRegisterSelf, "account")
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit || !slices.Contains(removedBlockWhys, read.Record.Why) {
		return nil
	}
	edit, err := r.policy.ChangeRule(read.Revision, subject, ActionApplicationRegisterSelf, "account", rights.RuleEdit{By: r.self()}, func() error { return nil })
	if err != nil {
		return err
	}
	if edit.Outcome != rwire.PolicyEditOutcomeApplied {
		return fmt.Errorf("rights edit %s", edit.Outcome)
	}
	return nil
}

func (r *runtimeRights) blockRegisterSelfBecause(program, why string) error {
	subject := rwire.Subject{Account: r.owner, Program: program}
	deny := false
	for attempt := 0; attempt < installationAttempts; attempt++ {
		read := r.policy.ReadRule(subject, ActionApplicationRegisterSelf, "account")
		if read.Outcome != rwire.RuleReadOutcomeFound && read.Outcome != rwire.RuleReadOutcomeExpired && read.Outcome != rwire.RuleReadOutcomeUnknown {
			return fmt.Errorf("read %s", read.Outcome)
		}
		if read.Outcome == rwire.RuleReadOutcomeFound && !read.Record.Rule.Permit {
			return nil
		}
		edit, err := r.policy.ChangeRule(read.Revision, subject, ActionApplicationRegisterSelf, "account",
			rights.RuleEdit{Permit: &deny, By: r.self(), Why: why}, func() error { return nil })
		if err != nil {
			return err
		}
		switch edit.Outcome {
		case rwire.PolicyEditOutcomeApplied:
			return nil
		case rwire.PolicyEditOutcomeConflict:
			continue
		}
		return fmt.Errorf("edit %s", edit.Outcome)
	}
	return errors.New("the policy kept changing")
}

// selfRegisteredSlotLimit is the Asks slot bound in characters.
const selfRegisteredSlotLimit = 200

// selfRegisteredRequests words the requests of name's kept manifest for its
// question: one entry per distinct request in the words the question gives
// every served action, and the app's own purpose sentence for each. A
// request without words is left out and logged. Entries that do not fit the
// slot end in one that sends the person to the app's page, which lists
// every request.
func (d *applicationDirectory) selfRegisteredRequests(ctx context.Context, name, title string) (string, string) {
	requests, purposes, _ := d.shownManifest(ctx, name, title)
	return requests, purposes
}

// shownManifest is what a question about name shows of its registered
// manifest: the requests and purposes slots of selfRegisteredRequests and
// the digest of the same manifest, read in one read.
func (d *applicationDirectory) shownManifest(ctx context.Context, name, title string) (requests, purposes, digest string) {
	if !d.lockRead(ctx) {
		return "", "", ""
	}
	var raw []byte
	if d.v3 != nil {
		raw, digest = d.v3.files[name].Raw, d.v3.files[name].Digest
	}
	d.mu.RUnlock()
	if raw == nil {
		return "", "", ""
	}
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		log.Printf("applications: the manifest of %s does not read, so its question lists no requests: %v", name, err)
		return "", "", digest
	}
	requests, purposes = selfRegisteredRequestWords(name, m.Requests, title, d.applicationTitle)
	return requests, purposes, digest
}

// manifestDigest is the digest of name's registered manifest, empty when
// none is registered.
func (d *applicationDirectory) manifestDigest(ctx context.Context, name string) string {
	digest, _ := d.manifestAt(ctx, name)
	return digest
}

// manifestAt is the digest of name's registered manifest and the revision
// of its entry, read in one read; both are empty when none is registered.
func (d *applicationDirectory) manifestAt(ctx context.Context, name string) (digest, revision string) {
	if !d.lockRead(ctx) {
		return "", ""
	}
	defer d.mu.RUnlock()
	if d.v3 == nil {
		return "", ""
	}
	e, ok := d.v3.entries[name]
	if !ok {
		return d.v3.files[name].Digest, ""
	}
	return d.v3.files[name].Digest, e.Revision
}

// selfRegisteredRequestWords are the requests and purposes slots for
// requests: one entry per distinct request in questionRequestWords, the
// app's own purpose sentence for each. names gives an app's title.
func selfRegisteredRequestWords(name string, requests []registrationwire.RequestedPermission, title string, names func(string) string) (string, string) {
	var lines, purposes []string
	seen := map[string]bool{}
	for _, r := range requests {
		var resource string
		_ = json.Unmarshal([]byte(r.Resource), &resource)
		line, ok := questionRequestWords(r.Action, resource, names)
		if !ok {
			log.Printf("applications: %s requests %s on %s, which has no words for its question, so the question leaves it out", name, r.Action, resource)
			continue
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		lines = append(lines, line)
		if p := strings.Join(strings.Fields(r.Purpose), " "); p != "" {
			purposes = append(purposes, line+": "+p)
		}
	}
	return selfRegisteredJoin(lines, title), selfRegisteredJoin(purposes, title)
}

// questionGrantWords are the question's requests and purposes slots for list.
func questionGrantWords(list []questionGrant, title string) (string, string) {
	var lines, purposes []string
	for _, g := range list {
		if slices.Contains(lines, g.Words) {
			continue
		}
		lines = append(lines, g.Words)
		if g.Purpose != "" {
			purposes = append(purposes, g.Words+": "+g.Purpose)
		}
	}
	return selfRegisteredJoin(lines, title), selfRegisteredJoin(purposes, title)
}

// selfRegisteredJoin joins entries with the question's separator within
// the slot bound; the entries that do not fit become one last entry.
func selfRegisteredJoin(entries []string, title string) string {
	for n := len(entries); n > 0; n-- {
		kept := entries[:n]
		if rest := len(entries) - n; rest > 0 {
			kept = append(slices.Clone(kept), fmt.Sprintf("and %d more, listed under Details", rest))
		}
		if joined := strings.Join(kept, asks.SelfRegisteredSeparator); utf8.RuneCountInString(joined) <= selfRegisteredSlotLimit {
			return joined
		}
	}
	if len(entries) == 0 {
		return ""
	}
	return fmt.Sprintf("%d requests, listed under Details", len(entries))
}
