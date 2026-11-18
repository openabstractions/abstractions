package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

const programReviewRetryDelay = time.Second

const programReviewGroupLimit = 16

func (g *shippedProgramReview) stop() {
	_ = g.closeReview()
}

func (g *shippedProgramReview) closeReview() error {
	if g == nil || g.cancel == nil {
		return nil
	}
	g.stopOnce.Do(func() {
		g.stopErr = g.stopReview()
		if g.stopErr != nil {
			g.report(g.stopErr)
		}
	})
	return g.stopErr
}

func (g *shippedProgramReview) stopReview() error {
	g.cancel()
	if worker := g.recheck.Swap(nil); worker != nil {
		worker.Stop()
	}
	g.keepWakeRecheck.Stop()
	// Join any answer already being checked or committed before closing its
	// application directory. This runs outside all provider and Book locks.
	g.effectMu.Lock()
	keeping := g.keeping
	g.effectMu.Unlock()
	if keeping != nil {
		<-keeping
	}
	g.effectMu.Lock()
	if g.keepWakeRetry != nil {
		g.keepWakeRetry.Stop()
		g.keepWakeRetry = nil
	}
	// Startup projects the durable Keep receipts for its own subscribers.
	g.keepWakes = nil
	g.effectMu.Unlock()
	return nil
}

func (g *shippedProgramReview) requestRecheck() {
	if worker := g.recheck.Load(); worker != nil {
		g.queued.Add(1)
		worker.Request()
	}
}

func (g *shippedProgramReview) recheckQuestion(ctx context.Context) {
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.askLocked(ctx, "", false); err != nil && ctx.Err() == nil {
		g.report(err)
	}
}

// A failed withdrawal or unclear save keeps its original request, hidden from
// local readers, until the Book can settle it. Delay persistent I/O retries.
func (g *shippedProgramReview) retryLocked() {
	if g.retry || g.ctx.Err() != nil {
		return
	}
	g.retry = true
	time.AfterFunc(programReviewRetryDelay, func() {
		g.mu.Lock()
		g.retry = false
		g.mu.Unlock()
		g.requestRecheck()
	})
}

func (g *shippedProgramReview) askLocked(ctx context.Context, needed string, replacement bool) error {
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if g.keeping != nil {
		g.checkAfterKeep = true
		return nil
	}
	check := g.queued.Load()
	delete(g.expired, needed)
	if g.stale {
		if err := g.retireLocked(); err != nil {
			return err
		}
	}
	members, err := g.reviewMembers(ctx)
	if err != nil {
		return errors.Join(err, g.retireLocked())
	}
	if g.requestKey != "" && !reviewGroupCurrent(g.members, members) {
		if err := g.retireLocked(); err != nil {
			return err
		}
		// Retirement may have observed an answer on the old group.
		members = g.remainingReviewMembers(members)
	}
	if g.question != "" {
		record, found, err := g.k.a.book.ApplicationRecord(g.question)
		if err != nil {
			g.retryLocked()
			return err
		}
		if found && g.reviewRecordMatches(record) {
			g.rememberDisposition(record)
			if record.Pending() || record.Option == "keep" {
				g.validated = check
				g.followReviewRecord(record)
				return nil
			}
		} else if !found {
			if g.expired == nil {
				g.expired = make(map[string]string, len(g.members))
			}
			for _, member := range g.members {
				if member.record.Key != needed {
					g.expired[member.record.Key] = member.digest
				}
			}
		}
		if err := g.retireLocked(); err != nil {
			return err
		}
		members = g.remainingReviewMembers(members)
	}
	if len(members) == 0 {
		return g.retireLocked()
	}
	if g.requestKey == "" {
		count := min(programReviewGroupLimit, len(members))
		if replacement {
			// Reserve space for the person's exact replacement. Earlier new
			// keys can fill the queue while the prior group is still live.
			for _, member := range members[count:] {
				if member.record.Key == needed {
					members[count-1] = member
					break
				}
			}
		}
		if err := g.startReviewRequest(ctx, members[:count]); err != nil {
			return err
		}
	}
	record, outcome, err := g.saveReviewRequest()
	if err != nil {
		g.retryLocked()
		return err
	}
	if outcome != "pending" && outcome != "answered" || !g.reviewRecordMatches(record) {
		return errors.Join(errors.New("program review: native question unavailable"), g.retireLocked())
	}
	g.question = record.ID
	if !g.reviewMembersCurrent(ctx, g.members) {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.retryLocked()
		return errors.Join(errors.New("program review: facts changed while saving the question"), g.retireLocked())
	}
	if err := g.markReview(ctx, g.members); err != nil {
		g.retryLocked()
		return errors.Join(err, g.retireLocked())
	}
	g.validated = check
	g.failedKey, g.failedRevision = "", ""
	g.rememberDisposition(record)
	g.followReviewRecord(record)
	return nil
}

func (g *shippedProgramReview) reviewRecordMatches(record asks.Record) bool {
	return record.ID != "" && record.Key == asks.ProgramReviewKey && record.About == g.occurrence &&
		record.AskerProgram == "" && record.Content != nil && maps.Equal(record.Content.Slots, g.requestSlots)
}

func (g *shippedProgramReview) captureReviewMember(ctx context.Context, candidate shippedImageReviewCandidate) (programReviewMember, bool) {
	if candidate.Cause == "shipped:outside" {
		return programReviewMember{}, false
	}
	reading, ok := g.d.programReviewReading(ctx, candidate.Key)
	record := reading.record
	if !ok || !programNeedsGroupReview(record, candidate.Cause) ||
		record.Revision != candidate.Revision || !g.reviewIntentPermits(ctx, reading) {
		return programReviewMember{}, false
	}
	held, digest, err := captureProgramReviewImage(ctx, record.Spec.Program)
	if err != nil {
		return programReviewMember{}, false
	}
	defer held.Close()
	fact := asks.ProgramReviewTarget{Program: record.Spec.Program, Revision: record.Revision, Cause: candidate.Cause,
		Spec: programReviewSpecDigest(record.Spec), Image: digest, FileKey: applicationV3HeldKey(held)}
	if fact.Cause == "approval:pending" && record.State == registration.StatePendingApproval && record.Verification != registration.VerificationChanged {
		fact.Cause = asks.ProgramReviewFirst
	}
	if record.IdentityEvidence == registration.IdentityEvidenceProgram && len(record.Spec.Providers) > 0 &&
		len(record.Spec.Applications) == 0 && len(record.Spec.Remotes) == 0 {
		fact.Supported = registrationProgramCodeAccepted(held.Code, held.Proof)
		if fact.Supported {
			fact.Title = groupedEngineReviewTitle(record.Spec)
		}
		// A first question names the program's own verified signer as its
		// publisher; a name the question cannot carry leaves it unnamed.
		if fact.Supported && fact.Cause == asks.ProgramReviewFirst && held.Code.Trusted {
			fact.Publisher = held.Code.Subject
			if _, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{fact}}); err != nil {
				fact.Publisher = ""
			}
		}
	}
	member := programReviewMember{record: record, fact: fact, declaredBy: reading.declaredBy, reading: reading}
	member.digest = programReviewMemberDigest(member, held.Code, held.Proof)
	return member, member.digest != "" && ctx.Err() == nil
}

// After native tools-folder admission, name the configured engine that each
// displayed facet matches. The new image's metadata supplies no title.
// A program inside an engine package root takes the package's title.
func groupedEngineReviewTitle(spec registration.RegistrationSpec) string {
	if title := packageTitle(spec.Program); title != "" {
		return title
	}
	// A program the component table lists takes the engine title of the
	// names it ships: the registration's own engine name, else the title
	// title an OA engine package declares for an earlier release's provider.
	var title string
	for _, provider := range spec.Providers {
		engineNames := make([]string, 0, len(provider.Engines))
		for _, e := range provider.Engines {
			engineNames = append(engineNames, e.Name)
		}
		name, known := product.EngineTitle(provider.Name, engineNames...)
		if !known || !product.ShipsProvider(spec.Program, provider.Name) || title != "" && name != title {
			return ""
		}
		title = name
	}
	return title
}

func (g *shippedProgramReview) reviewIntentPermits(ctx context.Context, reading programReviewReading) bool {
	if g.lockProviderIntent == nil {
		release, ok := g.lockReviewMask(ctx, []string{reading.record.Key})
		if ok {
			release()
		}
		return ok && (programReviewIntent{}).permits(reading)
	}
	intent, release, err := g.lockProviderIntent(ctx)
	if err != nil {
		return false
	}
	defer release()
	return intent.permits(reading)
}

func (g *shippedProgramReview) lockReviewMask(ctx context.Context, keys []string) (func(), bool) {
	if g.lockProviderMask == nil {
		return func() {}, true
	}
	return g.lockProviderMask(ctx, keys)
}

func sameReviewMember(a, b programReviewMember) bool {
	return a.fact == b.fact && a.digest == b.digest && reflect.DeepEqual(a.reading, b.reading)
}

func (g *shippedProgramReview) reviewMembersCurrent(ctx context.Context, members []programReviewMember) bool {
	for _, member := range members {
		current, ok := g.captureReviewMember(ctx, shippedImageReviewCandidate{member.record.Key, member.record.Revision, member.fact.Cause})
		if !ok || !sameReviewMember(member, current) {
			return false
		}
	}
	return ctx.Err() == nil
}

// markReview records the asked review. A mark that meets the start's
// adoption of host permissions runs again, provider fence included, once the
// adoption ends.
func (g *shippedProgramReview) markReview(ctx context.Context, members []programReviewMember) error {
	err := g.d.afterStartupAdoption(ctx, func() error {
		release := func() {}
		if g.lockProviderIntent != nil {
			intent, unlock, err := g.lockProviderIntent(ctx)
			if err != nil {
				return err
			}
			release = unlock
			for _, member := range members {
				if !intent.permits(member.reading) {
					release()
					return errors.New("program review: provider changed before recording the question")
				}
			}
		}
		return g.d.markProgramReview(ctx, members, g.question, release)
	})
	if err != nil {
		return err
	}
	for i := range members {
		member := &members[i]
		member.reading.approval.Review = member.reviewMark(g.question)
	}
	return nil
}

func (g *shippedProgramReview) reviewMembers(ctx context.Context) ([]programReviewMember, error) {
	candidates := append([]shippedImageReviewCandidate{}, g.latest...)
	pending, err := g.d.pendingProgramReviewCandidates(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[[2]string]bool, len(candidates))
	for _, candidate := range candidates {
		seen[[2]string{candidate.Key, candidate.Revision}] = true
	}
	for _, candidate := range pending {
		if !seen[[2]string{candidate.Key, candidate.Revision}] {
			candidates = append(candidates, candidate)
		}
	}
	members := make([]programReviewMember, 0, len(candidates))
	for _, candidate := range candidates {
		if member, ok := g.captureReviewMember(ctx, candidate); ok {
			members = append(members, member)
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].record.Key < members[j].record.Key })
	return g.remainingReviewMembers(members), ctx.Err()
}

func (g *shippedProgramReview) startReviewRequest(ctx context.Context, members []programReviewMember) error {
	facts := asks.ProgramReviewFacts{}
	for _, member := range members {
		facts.Targets = append(facts.Targets, member.fact)
	}
	sort.Slice(facts.Targets, func(i, j int) bool { return facts.Targets[i].Program < facts.Targets[j].Program })
	slots, err := asks.ProgramReviewSlots(facts)
	if err != nil {
		return err
	}
	for _, member := range members {
		_, _, mark, ok := g.d.programSelfEntry(member.record.Key)
		if !ok || mark.Question == "" {
			continue
		}
		id := mark.Question
		_, err := g.k.a.book.WithdrawProgramReviewPredecessor(id, selfRegisteredSlot(member.fact.Program), func() error {
			if !g.d.programReviewPredecessorCurrent(ctx, member.record.Key, member.fact.Revision, member.fact.Program, id) {
				return errors.New("program review: prior question changed")
			}
			return nil
		})
		// The predecessor read leaves queued retirements alone under Book.
		if g.d.lock(ctx) {
			g.d.unlock()
		}
		if err != nil {
			return err
		}
	}
	if !g.reviewMembersCurrent(ctx, members) {
		return errors.New("program review: facts changed before saving the question")
	}
	key, err := selfRegisteredRequestKey()
	if err != nil {
		return err
	}
	g.requestKey = key
	g.requestScope = selfRegistrationScope(g.k.a.scope, slots["occurrence"]+"\x00"+key)
	g.requestSlots = slots
	g.occurrence = slots["occurrence"]
	g.members = members
	return nil
}

func (g *shippedProgramReview) observeReviewRequest() (asks.Record, string, error) {
	if g.observe != nil {
		return g.observe(g.requestScope, g.requestKey)
	}
	return g.k.a.book.ObserveApplication(g.requestScope, g.requestKey)
}

func (g *shippedProgramReview) saveReviewRequest() (record asks.Record, outcome string, err error) {
	if g.uncertain {
		record, outcome, err = g.observeReviewRequest()
		if err != nil || outcome != "unknown" {
			return
		}
	}
	g.uncertain = true
	if g.admit != nil {
		record, outcome, err = g.admit(g.requestScope, g.requestKey, g.requestSlots)
	} else {
		record, outcome, err = g.k.a.book.AskApplicationFrom(g.requestScope, g.k.a.display, g.requestKey, asks.ProgramReviewKey, g.requestSlots,
			listen.Seen{Why: "service-owned review of the complete unresolved shipped-program snapshot"}, asks.Publisher{})
	}
	if err == nil {
		g.uncertain = false
		return
	}
	saveErr := err
	record, outcome, err = g.observeReviewRequest()
	if err != nil || outcome == "unknown" {
		err = errors.Join(saveErr, err)
	}
	return
}

func reviewGroupCurrent(group, eligible []programReviewMember) bool {
	for _, member := range group {
		if !slices.ContainsFunc(eligible, func(current programReviewMember) bool { return sameReviewMember(member, current) }) {
			return false
		}
	}
	return true
}

func programReviewMemberDigest(member programReviewMember, code identity.Code, proof identity.Proof) string {
	approval := member.reading.approval
	approval.Review = ""
	target := member.fact
	// A saved pending marker can change the presentation cause after restart.
	// The captured image and registry facts still describe the same decision.
	target.Cause = ""
	// A review stored before the publisher was recorded counts for the same
	// signed image: code binds the signer.
	target.Publisher = ""
	type facet struct {
		Reference registration.FacetReference
		Condition registrationFacetCondition
		Source    registration.Source
		Digest    string
	}
	facets := []facet{}
	for _, ref := range registrationReferences(member.record.Spec) {
		facets = append(facets, facet{ref, member.reading.conditions[ref], member.reading.sources[ref], member.reading.digests[ref]})
	}
	raw, err := json.Marshal(struct {
		Record     registration.Registration
		Target     asks.ProgramReviewTarget
		DeclaredBy string
		Saved      applicationV3Source
		Approval   registrationProgramApproval
		Facets     []facet
		Code       identity.Code
		Proof      identity.Proof
	}{member.record, target, member.declaredBy, member.reading.source, approval, facets, code, proof})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (member programReviewMember) reviewMark(question string) string {
	return member.record.Revision + ":" + question + ":" + member.digest
}

func (member programReviewMember) previousReview() string {
	rest, ok := strings.CutPrefix(member.reading.approval.Review, member.record.Revision+":")
	id, digest, hasDigest := strings.Cut(rest, ":")
	if !ok || !hasDigest || id == "" || digest != member.digest {
		return ""
	}
	return id
}

func (g *shippedProgramReview) remainingReviewMembers(members []programReviewMember) []programReviewMember {
	out := members[:0]
	for _, member := range members {
		if g.expired[member.record.Key] == member.digest {
			continue
		}
		if prior, ok := g.dismissed[member.record.Key]; ok && prior.digest == member.digest {
			continue
		}
		if id := member.previousReview(); id != "" {
			record, found, err := g.k.a.book.ApplicationRecord(id)
			if err != nil {
				g.retryLocked()
				continue
			}
			if found && reviewDismissesMember(record, member) {
				continue
			}
		}
		out = append(out, member)
	}
	return out
}

func reviewDismissesMember(record asks.Record, member programReviewMember) bool {
	if record.Key != asks.ProgramReviewKey || record.AskerProgram != "" || record.Pending() ||
		record.AnsweredBy != asks.AnsweredByOperator || !reviewDismissesGroup(record.Option) || record.Content == nil {
		return false
	}
	facts, err := asks.ProgramReviewFactsFromSlots(record.Content.Slots)
	if err != nil {
		return false
	}
	want := member.fact
	want.Cause = ""
	for _, fact := range facts.Targets {
		fact.Cause = ""
		if fact == want {
			return true
		}
	}
	return false
}

func reviewDismissesGroup(option string) bool { return option == "not_now" || option == "repair" }

func (g *shippedProgramReview) rememberDisposition(record asks.Record) {
	if record.ID != g.question || record.Key != asks.ProgramReviewKey || record.About != g.occurrence ||
		record.AskerProgram != "" || record.Pending() || record.AnsweredBy != asks.AnsweredByOperator || !reviewDismissesGroup(record.Option) ||
		record.Content == nil || !maps.Equal(record.Content.Slots, g.requestSlots) {
		return
	}
	if g.dismissed == nil {
		g.dismissed = make(map[string]programReviewMember)
	}
	for _, member := range g.members {
		g.dismissed[member.record.Key] = member
	}
}

func (g *shippedProgramReview) retireLocked() error {
	g.stale = true
	if g.question == "" && g.uncertain {
		record, outcome, err := g.observeReviewRequest()
		if err != nil {
			g.retryLocked()
			return err
		}
		switch outcome {
		case "unknown", "gone":
		case "pending", "answered":
			if !g.reviewRecordMatches(record) {
				return errors.New("program review: unclear request identity")
			}
			g.question = record.ID
		default:
			return errors.New("program review: unclear request outcome")
		}
	}
	if g.question != "" {
		var err error
		if g.withdraw != nil {
			_, err = g.withdraw(g.question)
		} else {
			_, err = g.k.a.book.WithdrawProgramReview(g.question)
		}
		if err != nil {
			g.retryLocked()
			return err
		}
		record, found, err := g.k.a.book.ApplicationRecord(g.question)
		if err != nil {
			g.retryLocked()
			return err
		}
		if found {
			if record.Pending() && g.reviewRecordMatches(record) {
				g.retryLocked()
				return errors.New("program review: withdrawal did not settle the original question")
			}
			g.rememberDisposition(record)
		}
	}
	g.occurrence, g.question, g.requestScope, g.requestKey = "", "", "", ""
	g.requestSlots = nil
	g.members = nil
	g.uncertain, g.stale, g.following = false, false, false
	return nil
}
