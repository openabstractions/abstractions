package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/clock"
	"github.com/openabstractions/abstraction-identity/go/budget"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	cas "github.com/openabstractions/abstraction-cas/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"

	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// firstUseActions are the shared catalogue's supported exact first-use actions:
// spending (research/rights-defaults/DECISION.md §2), lending (VISION 2026-09-22,
// research/model-bridge/DECISION.md rule 3), and named credential Use.
var firstUseActions = grants.FirstUseActions()

// maxFirstUseGenerations bounds how many retired questions one program, action
// and resource may follow with a new one.
const maxFirstUseGenerations = 16

// firstUseRefuseInterval is how long a refuse stands before the next refusal
// of the same program, action and resource asks again (ASK-R2): a refuse
// means "not this time", and the person is asked at most this often.
var firstUseRefuseInterval = grants.FirstUseRefuseInterval

// runtimeAsks composes the asks application book into the runtime: questions
// programs admit under the question.ask rule, the operator profile the
// operator programs answer through, and the runtime's own first-use questions.
type runtimeAsks struct {
	// flights runs the completion of each recorded operator Allow.
	flights allowFlights
	// openAsk orders an open question's pending read and its admission
	// (applicationV3OneCall); it is never held while waiting for an answer.
	openAsk sync.Mutex
	// answeredBy holds the answering app's title of each action approval
	// an answering chat answered since the runtime started.
	answeredBy     sync.Map
	changedMu      sync.Mutex
	changedReviews map[string]*changedReview
	// changedSeen is each changed app's newest refused image, kept while
	// the app waits for the person however its question ended.
	changedSeen []asks.ProgramReviewTarget
	book        *asks.Book
	// opening follows the Book's comparison with the rights state.
	opening  bookOpening
	endpoint string
	rights   *runtimeRights
	report   func(error)
	scope    string
	display  string
	// launcherRefusals holds the diagnostic history across Wait connections.
	launcherRefusals launcherRefusalLog
	// boxes is the runtime's box root, where OA records every box and its
	// workspace (provider-kit KIT-B7); empty when it cannot be named.
	boxes string
	// applied names the first-use questions whose delegated allow wrote its
	// target permit (ASK-R4 effect applied).
	applied *appliedEffects
	// tierFacts are what the runtime knows about a first-use resource for its
	// tier (grants.FirstUseTier, ASK-R6): which inference servers run here and
	// which registries it lists. The zero value knows nothing, so nothing on
	// a server or a registry is routine.
	tierFacts grants.TierFacts
	// servers lists the router's model servers, local and hosted, for a
	// permission request that joins a first-use question (ASK-A14). Nil
	// lists none.
	servers func() []*router.Host
	// settler withdraws pending typed requests a rights change settled
	// (ASK-A13, RIGHTS-R23).
	settler permissionSettler
	// logs receives the runtime's own diagnostic records; nil writes none.
	logs logstore.Sink
	// Host-bound Allows join startup before the retained Book is pinned.
	hostBindingOwner *runtimeProviders
	// boxFolders owns box.folder.change: its folder checks and its effect.
	boxFolders    boxFolderAsks
	messageAccess messageAccessRequests
}

// maxAppliedEffects bounds the applied-effect record, the same bound as the
// Book's admissions (ASK-P2); the oldest entry leaves first.
const maxAppliedEffects = asks.MaxApplicationAdmissions

// appliedEffects is the runtime's record, beside the Book, of first-use
// questions whose delegated allow applied its target permit. A later
// not_granted refusal for such a question means the permit lapsed, revoked or
// expired, and the question is asked again (ASK-R2). An allow whose effect
// conflicted or failed is absent, so its answered record stays for the
// operator's rule retry. A nil record knows of no applied effect.
//
// The file is read and changed through cas within maxAppliedEffectsBytes. A
// file that does not decode, or exceeds the bound, is reported once and set
// aside beside itself (first-use-effects.json.corrupt), and the record starts
// empty: those questions replay until a person dismisses them, as before
// their effect was recorded.
type appliedEffects struct {
	path   string
	report func(error)
	mu     sync.Mutex
	// keepAll never drops an id to make room: a full record refuses the add.
	keepAll bool
	// setAsideSeen reports that an unreadable record was set aside.
	setAsideSeen bool
	// beforeSetAside runs before an unreadable record is set aside.
	beforeSetAside func()
}

// maxAppliedEffectsBytes bounds the file: maxAppliedEffects ids of 32 hex
// characters, indented, with room to spare.
const maxAppliedEffectsBytes = 512 << 10

type appliedEffectsFile struct {
	Applied []string `json:"applied"`
}

// errCorruptEffects marks a record that does not decode or exceeds its bound.
var errCorruptEffects = errors.New("first-use effects record is unreadable")

func decodeAppliedEffects(raw []byte) (appliedEffectsFile, error) {
	var f appliedEffectsFile
	if len(raw) == 0 {
		return f, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return f, fmt.Errorf("%w: %v", errCorruptEffects, err)
	}
	return f, nil
}

// setAside moves an unreadable record out of the way and reports it once.
// Callers hold e.mu.
func (e *appliedEffects) setAside(cause error) error {
	if err := os.Rename(e.path, e.path+".corrupt"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("setting aside %s: %w", e.path, err)
	}
	if e.report != nil {
		e.report(fmt.Errorf("%s set aside as %s.corrupt; questions answered before it ask nothing new until dismissed: %w", e.path, filepath.Base(e.path), cause))
	}
	return nil
}

func (e *appliedEffects) change(edit func([]string) []string) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	write := func() error {
		return cas.ChangeLimit(e.path, maxAppliedEffectsBytes, func(current []byte) ([]byte, error) {
			f, err := decodeAppliedEffects(current)
			if err != nil {
				return nil, err
			}
			f.Applied = edit(f.Applied)
			if len(f.Applied) > maxAppliedEffects && !e.keepAll {
				f.Applied = f.Applied[len(f.Applied)-maxAppliedEffects:]
			}
			raw, err := json.MarshalIndent(f, "", "  ")
			if err != nil {
				return nil, err
			}
			return append(raw, '\n'), nil
		})
	}
	err := write()
	if errors.Is(err, errCorruptEffects) || errors.Is(err, cas.ErrTooLarge) && !e.keepAll {
		e.setAsideSeen = errors.Is(err, errCorruptEffects) || e.setAsideSeen
		if e.beforeSetAside != nil {
			e.beforeSetAside()
		}
		if err = e.setAside(err); err == nil {
			err = write()
		}
	}
	return err
}

func (e *appliedEffects) add(id string) error {
	return e.change(func(ids []string) []string {
		if slices.Contains(ids, id) {
			return ids
		}
		return append(ids, id)
	})
}

func (e *appliedEffects) remove(id string) error {
	return e.change(func(ids []string) []string {
		return slices.DeleteFunc(ids, func(s string) bool { return s == id })
	})
}

func (e *appliedEffects) has(id string) (bool, error) {
	if e == nil {
		return false, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	raw, err := cas.ReadLimit(e.path, maxAppliedEffectsBytes)
	var f appliedEffectsFile
	if err == nil {
		f, err = decodeAppliedEffects(raw)
	}
	if errors.Is(err, errCorruptEffects) || errors.Is(err, cas.ErrTooLarge) {
		return false, e.setAside(err)
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(f.Applied, id), nil
}

func asksEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("asks-application-v1", "asks", "asks")
}

// composeAsks opens the application book in the runtime state directory. It
// needs the runtime's rights: asking is decided by a rule, and first-use
// questions follow its decisions.
func composeAsks(options runtimeFlags, r *runtimeRights, report func(error)) (*runtimeAsks, error) {
	if r == nil {
		return nil, nil
	}
	state, err := credentialsState(options)
	if err != nil || state == "" {
		return nil, err
	}
	dir := filepath.Join(state, "asks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	book, err := asks.OpenApplicationBook(dir)
	if book == nil {
		return nil, err
	}
	if err != nil && report != nil {
		// A Book file held or unreadable at this moment stays closed; its
		// opening reads it again until it opens.
		report(fmt.Errorf("asks: the Book could not be read at the start; it opens once it reads: %w", err))
	}
	r.fullTools = newFullToolsRemovals(filepath.Join(dir, "full-tools-removals.json"), report)
	r.fullTools.load()
	if err := keepOpenQuestions(book); err != nil {
		return nil, err
	}
	endpoint, err := asksEndpoint(options)
	if err != nil {
		return nil, err
	}
	// The runtime asks as itself, in the scope the application service would
	// derive for its executable.
	self := r.self()
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("asks: observe runtime executable: %w", err)
	}
	a := &runtimeAsks{book: book, endpoint: endpoint, rights: r, report: report,
		scope: asks.ApplicationOwnerProgramScope(r.kind, self.Account, executable), display: asks.AskerDisplay(executable),
		applied: &appliedEffects{path: filepath.Join(dir, "first-use-effects.json"), report: report}}
	if root, err := boxRoot(options.stateDir); err == nil {
		a.boxes = root
	}
	r.firstUse = a.admitFirstUse
	r.connectAsk = a.admitConnect
	r.awaitConnect = a.awaitConnect
	r.allowsWake = a.settleSoon
	r.allowsRemoved = a.releaseAllowsOf
	r.awaitBook = a.awaitBook
	r.firstUseAnswered = a.firstUseAnswered
	a.bindFullToolsQuestions()
	r.firstUseHost = a.admitSelectedHostFirstUse
	r.firstUseExtension = a.admitFirstUseFromExtension
	r.awaitQuestions = a.awaitQuestions
	r.confirmAllowedQuestions = a.confirmAllowedQuestions
	r.pendingQuestions = a.pendingQuestions
	r.pendingQuestionsContext = a.pendingQuestionsContext
	r.pairedInput = a.admitPairedInput
	r.pairedInputWithContext = a.admitPairedInputWithContext
	r.typedFirstUse = a.admitTypedService
	if r.policy != nil {
		// The start compares the Book with the rights state
		// (openAfterRights); until then a first use reads unavailable.
		cause := errNotYetCompared
		a.opening.closed.Store(&cause)
		a.bindChangedProgram(r)
		policy := r.policy
		markAnswers(book, policy)
	}
	return a, nil
}

// authorizeOperator admits the rights operator programs to answer questions.
func (a *runtimeAsks) authorizeOperator(ctx context.Context, peer *identity.Peer) error {
	if a.rights.authorizeOperator(ctx, peer) != nil {
		return asksservice.ErrOperatorForbidden
	}
	return ctx.Err()
}

// askPolicy refuses the runtime's own question key to applications, then
// decides abstraction.asks/question.ask on account.
func (a *runtimeAsks) askPolicy(decisions host.Decider) asksservice.AskPolicy {
	decide := host.AskPolicyFromRights(decisions)
	return func(ctx context.Context, peer *identity.Peer, key string) error {
		if asks.RuntimeOnlyKey(key) {
			return fmt.Errorf("asks: %s is admitted by the runtime only", key)
		}
		if asks.AboutBox(key) {
			// A box asks box.folder.change for itself (ruling 2026-12-05
			// batch 2, 7(b)); otherwise only OA's own launcher, the runtime's
			// program, asks about a box. The box resolver then checks the box
			// it names (ASK-B1).
			if _, boxed := identity.BoxSubjectOf(peer); boxed && key == asks.BoxFolderChangeKey {
				return nil
			}
			return a.ownProgram(peer)
		}
		return decide(ctx, peer, key)
	}
}

// configure publishes the application and operator profiles on one endpoint
// and registers the asks rights action.
func (a *runtimeAsks) configure(o *host.Options) {
	if a == nil {
		return
	}
	o.QuestionBook, o.QuestionEndpoint, o.QuestionOperator = a.book, a.endpoint, a.authorizeOperator
	// The runtime asks in its own owner scope; another process of its image
	// asks, observes and withdraws in a scope of its own (architect ruling
	// 2026-11-27, runtime image is not the runtime).
	o.QuestionServingScope, o.QuestionServing = a.scope, a.rights.serving
	o.QuestionPresenter = applicationSession
	o.QuestionAskPolicy = a.askPolicy(a.rights.decider())
	o.QuestionBoxResolver = a.resolveBox
	o.QuestionBoxAdmit, o.QuestionBoxAnswer = a.admitBoxQuestion, a.awaitBoxAnswer
	o.QuestionNotificationPolicy, o.QuestionNotificationBlocked = a.notificationPolicy, a.notificationBlocked
	o.QuestionResponder = a.authorizeResponder
	o.QuestionResponderWait = a.responderEnrolled
	o.QuestionResponderAdmission = a.admitResponder
	o.QuestionResponderRefusal = a.connectorCaller
	o.QuestionChoiceResponder = a.authorizeChoiceAnswerer
	o.QuestionActionAsk, o.QuestionActionResponder, o.QuestionActionAnswered = a.authorizeActionAsk, a.authorizeActionAnswerer, a.actionAnswered
	o.QuestionActionPrepare = a.prepareActionAnswerer
	o.QuestionActionUnused = a.actionUnused
	o.QuestionActionAnswerer = a.actionAnswererName
	o.QuestionActionAsked = func() {
		if a.rights.approvalAsked != nil {
			a.rights.approvalAsked()
		}
	}
	o.QuestionAnsweringRequest = a.requestAnswering
	o.QuestionPermissionPrepare = a.preparePermission
	o.QuestionPermissionObserve = a.observePermission
	o.RightsFirstUseAllow = a.applyOperatorAllow
	o.RightsPermissionAllow, o.RightsPermissionUndo = a.applyPermissionAllow, a.undoPermissionEffect
	o.RightsActions = append(o.RightsActions, askswire.ResourceActions...)
}

// applyOperatorAllow connects the Book's actual admitted occurrence to its
// complete policy effect. The Book stays pinned until the rights replacement;
// both lock waits share the receiving call's context.
//
// After the report, a proved-unsaved Allow can be released for a fresh
// question. A provider connection keeps its recorded Allow for its own retry.
func (a *runtimeAsks) applyOperatorAllow(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error) (rwire.PolicyEdit, error) {
	flight, err := a.joinOperatorAllow(ctx, by, id, authorize, false)
	if flight == nil {
		return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, err
	}
	switch flight.outcome {
	case allowNotRecorded:
		return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeInvalid}, err
	case allowSaved, allowRefused:
		return flight.policy, flight.err
	}
	result := flight.policy
	if result.Outcome == rwire.PolicyEditOutcomeApplied || result.Outcome == 0 {
		result = rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}
	}
	return result, flight.err
}

// joinOperatorAllow admits an operator's Apply and joins the runtime's
// completion of the answer it names. A caller whose own lifetime ends first
// returns a nil flight; the completion goes on.
func (a *runtimeAsks) joinOperatorAllow(ctx context.Context, by rwire.Subject, id string, authorize func() error, typed bool) (*allowFlight, error) {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || authorize == nil || by.Account != a.rights.owner {
		return &allowFlight{outcome: allowNotRecorded}, nil
	}
	if err := authorize(); err != nil {
		return &allowFlight{outcome: allowNotRecorded}, err
	}
	record, found, err := a.book.ApplicationRecord(id)
	if err != nil {
		return nil, err
	}
	if !found || !recordedOperatorAllow(record) || (record.TypedPermission != nil) != typed {
		return &allowFlight{outcome: allowNotRecorded}, nil
	}
	return a.joinAllow(ctx, id, by)
}

// pairAllowed wakes the chats' message watches after the person allowed an
// answering chat to answer an app's action approvals, so the chat told of a
// waiting approval reads it at once.
func (a *runtimeAsks) pairAllowed(ctx context.Context, id string) {
	if a.rights.approvalAsked == nil {
		return
	}
	pair := false
	_, _ = a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, _ string, _ []string) error {
		if permission, ok := asks.PermissionForRecord(a.rights.owner, record); ok {
			for _, target := range permission.Targets {
				_, isPair := rights.MetaPairApplication(target.Resource)
				pair = pair || target.Action == asks.AnswerAction && isPair
			}
		}
		return nil
	})
	if pair {
		a.rights.approvalAsked()
	}
}

func (a *runtimeAsks) saveOperatorAllow(caller context.Context, by rwire.Subject, expected, id string, authorize func() error) (rwire.PolicyEdit, bool, bool, bool, error) {
	changed := a.hostViewChanged()
	result, provider, attempted, unsaved, retry, err := a.tryOperatorAllow(caller, by, expected, id, authorize)
	if !provider && attempted && unsaved && retry && result.Outcome != rwire.PolicyEditOutcomeApplied &&
		result.Outcome != rwire.PolicyEditOutcomeConflict && errors.Is(err, errOldMessageFacts) {
		result, provider, attempted, unsaved, retry, err = a.tryOperatorAllow(caller, by, expected, id, authorize)
	}
	// A host edit that withdrew the serving view after the Allow waited for
	// it wrote nothing; the Allow waits for the next publication and saves
	// then, within the caller's lifetime. A view that stands unchanged
	// since the attempt began refuses the next one too, and ends the retries.
	for attempted && unsaved && retry && errors.Is(err, rights.ErrHostViewNotReady) && closed(changed) {
		changed = a.hostViewChanged()
		result, provider, attempted, unsaved, retry, err = a.tryOperatorAllow(caller, by, expected, id, authorize)
	}
	return result, provider, attempted, unsaved, err
}

// hostViewChanged closes at the next change of the serving host view; nil
// without one.
func (a *runtimeAsks) hostViewChanged() <-chan struct{} {
	if a.hostBindingOwner == nil || a.hostBindingOwner.hostBindings == nil {
		return nil
	}
	return a.hostBindingOwner.hostBindings.stateChanged()
}

// closed reports a signal that has fired; nil never has.
func closed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

// tryOperatorAllow saves within caller, the answering call's own lifetime;
// it sets no deadline of its own. A host-bound Allow first waits for the
// serving host view: a host authority edit withdraws the view until it
// publishes. retry reports that the call was still live when the save
// returned.
func (a *runtimeAsks) tryOperatorAllow(caller context.Context, by rwire.Subject, expected, id string, authorize func() error) (_ rwire.PolicyEdit, provider, attempted, unsaved, retry bool, _ error) {
	result := rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeInvalid}
	// Meta-rule and native message permits need eligibility preparation. Identify that from
	// the retained occurrence, release Book, then prepare before the pinned edit.
	meta, hostBound, message := false, false, false
	var providerPair *asks.PermissionRequest
	var subjects []rwire.Subject
	_, err := a.book.WithApplicationRecordContext(caller, id, func(record asks.Record, scope string, _ []string) error {
		if permission, ok := asks.PermissionForRecord(a.rights.owner, record); ok {
			for _, target := range permission.Targets {
				if !rights.IsMetaRule(target.Action, target.Resource) && !slices.ContainsFunc(subjects, func(s rwire.Subject) bool { return s.Account == target.Account && s.Program == target.Program }) {
					subjects = append(subjects, rwire.Subject{Account: target.Account, Program: target.Program})
				}
			}
			for _, target := range permission.Targets {
				meta = meta || rights.IsMetaRule(target.Action, target.Resource) || target.Action == ActionApplicationMessage
				message = message || target.Action == ActionApplicationMessage
				hostBound = hostBound || scope == a.scope && !record.Pending() && record.Option == "allow" &&
					record.AnsweredBy != asks.AnsweredByResponder && by.Account == a.rights.owner && strings.HasPrefix(target.Resource, "host:")
			}
			_, pair := asks.ProviderPermissionName(permission)
			provider = provider || pair
			if pair && !record.Pending() && record.Option == "allow" && scope == a.scope && by.Account == a.rights.owner {
				copy := permission
				copy.Targets = slices.Clone(permission.Targets)
				providerPair = &copy
			}
		}
		return nil
	})
	if err != nil {
		return result, provider, attempted, false, false, err
	}
	if hostBound && a.hostBindingOwner != nil {
		if authorize == nil {
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, nil
		}
		if err := authorize(); err != nil {
			return result, provider, attempted, false, false, err
		}
		finish, err := a.hostBindingOwner.joinStartupHostMutation(caller, true)
		if err != nil {
			// Nothing was written: this Allow is proved unsaved, and the
			// owner's rule releases it so the next request asks afresh
			// (releaseUnsavedAllow). Held, it left the app refused with no
			// question waiting.
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, true, true, false, nil
		}
		defer finish()
	}
	ctx := caller
	var providerGuard func() error
	if providerPair != nil {
		if authorize == nil {
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, nil
		}
		if err := authorize(); err != nil {
			return result, provider, attempted, false, false, err
		}
		if applied, err := a.rights.policy.AppliedFirstUseAllow(id); err != nil {
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, nil
		} else if !applied {
			if a.rights.providerSetupGuard == nil {
				return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, nil
			}
			providerGuard, err = a.rights.providerSetupGuard(ctx, *providerPair)
			if err != nil {
				return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, nil
			}
		}
	}
	if meta {
		ctx, err = a.rights.policy.PrepareMetaHolderContext(ctx)
		if err != nil {
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, err
		}
	}
	if message && a.rights.applications != nil {
		// The message permit's admission checks facts prepared here, outside
		// its locks: a registration write may clear the published ones.
		facts, err := a.rights.applications.currentMessagingFacts(ctx)
		if err != nil {
			return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, false, false, err
		}
		ctx = withMessagingFacts(ctx, facts)
	}
	var providerGuardFailure error
	unsaved, err = a.pinPermissionEdit(ctx, id, subjects, func(ctx context.Context, record asks.Record, scope string, retained []string) error {
		if scope != a.scope || record.Pending() || record.Option != "allow" || record.AnsweredBy == asks.AnsweredByResponder || by.Account != a.rights.owner {
			return nil
		}
		permission, ok := asks.PermissionForRecord(a.rights.owner, record)
		if !ok || grants.FirstUseMode(permission.Targets[0].Action, permission.Targets[0].Resource) == rwire.PermissionFirstUseNone {
			return nil
		}
		if _, pair := asks.ProviderPermissionName(permission); pair && (providerPair == nil || !slices.Equal(permission.Targets, providerPair.Targets)) {
			return nil
		}
		rules := grants.FirstUsePermissionRules(a.rights.owner, askclient.RecordMetadata{ID: record.ID, Key: record.Key, Option: record.Option}, permission)
		if len(rules) == 0 {
			return nil
		}
		permit := true
		edit := rights.RuleEdit{Permit: &permit, By: by, Why: grants.FirstUseWhy, Exact: true, Asker: record.AskerImage, AskerRequired: record.AuditMarked()}
		if len(rules) == 1 && rights.IsMetaRule(rules[0].Action, rules[0].Resource) {
			// The enrollment asked at first use carries the operator UI's
			// reason (ASK-R10, RIGHTS-R16).
			program := rules[0].Subject.Program
			edit.Why = grants.EnrollmentWhy(strings.TrimSuffix(filepath.Base(program), filepath.Ext(program)))
			if asking, pair := rights.MetaPairApplication(rules[0].Resource); pair {
				edit.Why = grants.ActionApprovalWhy(a.programDisplayTitle(ctx, program), a.applicationDisplayTitle(asking))
			}
		}
		var err error
		attempted = true
		result, err = a.rights.policy.ApplyFirstUseAllow(ctx, expected, rules, edit, record.ID, retained, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := a.rights.fullToolsSendersPresent(rules); err != nil {
				return err
			}
			if providerGuard != nil {
				if err := providerGuard(); err != nil {
					providerGuardFailure = err
					return err
				}
			}
			return authorize()
		})
		a.rights.noteAllowNotApplied(rules[0].Subject.Program, record.ID, err)
		return err
	})
	if providerGuardFailure != nil && unsaved {
		return rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}, provider, attempted, true, false, nil
	}
	if !unsaved && err == nil && result.Outcome != rwire.PolicyEditOutcomeApplied {
		result = rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeUnavailable}
	}
	return result, provider, attempted, unsaved, ctx.Err() == nil, err
}

// useTierFacts tells the answerer check which inference servers
// OpenAbstractions runs on this machine and which registries the runtime
// lists (grants.TierFacts). A server is routine only as a native provider
// reached over authenticated local IPC whose declaration has product
// standing (managed); a loopback HTTP endpoint can forward to a paid hosted
// service (ASK-R6).
func (a *runtimeAsks) useTierFacts(hosts func() []*router.Host, managed func(*router.Host) bool, registries []string) {
	if a == nil {
		return
	}
	a.servers = hosts
	listed := slices.Clone(registries)
	a.tierFacts = grants.TierFacts{ListedRegistry: func(name string) bool { return slices.Contains(listed, name) }}
	if hosts != nil && managed != nil {
		a.tierFacts.LocalServer = func(name string) bool {
			return slices.ContainsFunc(hosts(), func(h *router.Host) bool {
				return h != nil && h.Name == name && h.OnThisMachine() && h.Wire == router.WireNative && managed(h)
			})
		}
	}
}

// hosts is how the answerer check reads the router's current hosts for a
// first-use tier; nil without inference.
func (r *runtimeInference) hosts() func() []*router.Host {
	if r == nil || r.router == nil {
		return nil
	}
	return r.router.Hosts
}

// managedHost is how the answerer check reads product standing for a
// router host; nil without inference.
func (r *runtimeInference) managedHost() func(*router.Host) bool {
	if r == nil || r.providers == nil {
		return nil
	}
	return r.providers.managedHost
}

// answerer is who answers: the subject the call bound and its code's
// publisher (ASK-R7). For a connector the subject identifies its proven
// launcher for binder diagnostics, and connector carries the caller's program
// so the answering paths can refuse it.
type answerer struct {
	subject   rwire.Subject
	publisher asks.Publisher
	connector string
}

// responderEnrolled checks Wait's answering enrollment and records a refusal
// of the connector's launcher at the binding boundary.
func (a *runtimeAsks) responderEnrolled(ctx context.Context, peer *identity.Peer) (bool, error) {
	who, err := a.bindAnswerer(peer, true)
	if err != nil {
		return false, err
	}
	enrolled, _, err := a.answererGate(ctx, who)
	return enrolled, err
}

func (a *runtimeAsks) authorizeResponder(ctx context.Context, peer *identity.Peer, record asks.Record, scope, option string) (asksservice.ResponderEffect, error) {
	who, err := a.answererOf(ctx, peer)
	if err != nil {
		return nil, err
	}
	return a.authorizeAnswerer(ctx, who, record, scope, option)
}

// admitResponder checks the caller before Asks opens the Book. Enrollment is
// evaluated by the record or enrollment request. Only responder-wait binds
// through responderEnrolled and can record the launcher diagnostic.
func (a *runtimeAsks) admitResponder(ctx context.Context, peer *identity.Peer) error {
	who, err := a.answererOf(ctx, peer)
	if err != nil {
		return err
	}
	_, _, err = a.answererGate(ctx, who)
	return err
}

// authorizeAnswerer keeps first-use and typed permission questions with the
// person until delegated permission answers have a reviewed save order.
func (a *runtimeAsks) authorizeAnswerer(context.Context, answerer, asks.Record, string, string) (asksservice.ResponderEffect, error) {
	return nil, asksservice.ErrResponderForbidden
}

// answererRule is the asks answerer rule composed with this runtime's facts:
// its account, its own program and the operator programs (asks
// AnswererRule).
func (a *runtimeAsks) answererRule() asks.AnswererRule {
	return a.rights.answererRule()
}

// answererGate is the part of the answerer check every question kind shares:
// the asks rule's answerer part (ASK-R3, ASK-R5, ASK-R7, ASK-R9: the
// receiving account, no foreign code, no operator program), then the
// enrollment, which only rights can read. It reports whether that
// enrollment is current; a question kind without exact delegations refuses
// when it is not. The check it returns serves the party rule that follows.
func (a *runtimeAsks) answererGate(ctx context.Context, who answerer) (bool, *asks.AnswerCheck, error) {
	if err := refuseConnectorAnswerer(who); err != nil {
		return false, nil, err
	}
	enrolled := a.rights.decide(ctx, who.subject, asks.AnswerAction, rights.MetaScopeApps)
	if enrolled.Outcome == rwire.DecisionOutcomeUnavailable {
		return false, nil, rights.ErrMetaHolderUnavailable
	}
	check, err := a.rights.answererCheck(who.subject.Account, who.subject.Program, who.publisher)
	if err != nil {
		return false, nil, err
	}
	return enrolled.Outcome == rwire.DecisionOutcomePermitted, check, nil
}

// requestAnswering is responder@1's RequestAnswering (asks ASK-R10): it binds
// the peer and asks for its right to answer for the person.
func (a *runtimeAsks) requestAnswering(ctx context.Context, peer *identity.Peer) rwire.Decision {
	who, err := a.answererOf(ctx, peer)
	if err != nil {
		return rwire.Decision{Outcome: rwire.DecisionOutcomeForbidden}
	}
	return a.askForAnswering(ctx, who)
}

// askForAnswering asks for who's enrollment like any other right: the
// answerer gate refuses a script host, an operator program and another
// account, and the runtime's own program is refused too; a current
// enrollment reads permitted; otherwise the decision is not_granted and the
// runtime admits its first-use question for abstraction.asks/question.answer
// on apps. That question is administrative, so the person answers it and an
// answerer never can (ASK-R6).
func (a *runtimeAsks) askForAnswering(ctx context.Context, who answerer) rwire.Decision {
	decision := a.answeringEligibility(ctx, who)
	if decision.Outcome == rwire.DecisionOutcomeNotGranted && a.rights.firstUse != nil {
		a.rights.firstUse(ctx, who.subject, func() asks.Publisher { return who.publisher }, asks.AnswerAction, rights.MetaScopeApps)
	}
	return decision
}

// answeringEligibility is shared by responder enrollment and the exact public
// permission request. Both retain ASK-R7's native caller exclusions.
func (a *runtimeAsks) answeringEligibility(ctx context.Context, who answerer) rwire.Decision {
	_, check, err := a.answererGate(ctx, who)
	switch {
	case errors.Is(err, asksservice.ErrResponderForbidden):
		return rwire.Decision{Outcome: rwire.DecisionOutcomeForbidden}
	case err != nil:
		return rwire.Decision{Outcome: rwire.DecisionOutcomeUnavailable}
	case check.Runtime():
		return rwire.Decision{Outcome: rwire.DecisionOutcomeForbidden}
	}
	return a.rights.decide(ctx, who.subject, asks.AnswerAction, rights.MetaScopeApps)
}

// authorizeChoiceAnswerer keeps shared choices with the person or requester
// until a related-party decision can be made in the Book edit (question 67).
// Asks checks caller admission separately before opening the Book.
func (a *runtimeAsks) authorizeChoiceAnswerer(context.Context, *identity.Peer, asks.ChoiceCandidate) (asksservice.ChoiceResponderEffect, error) {
	return nil, asksservice.ErrResponderForbidden
}

// exactDelegation is an exact, expiring question.answer permit for one
// target and option (ASK-R3), with the policy revision it was read at.
type exactDelegation struct {
	revision string
	expires  time.Time
}

// exactDelegation reads the answerer's exact delegation for one target and
// option. It is nil with ErrResponderForbidden when there is none, and nil
// with another error when the policy cannot be read.
func (a *runtimeAsks) exactDelegation(responder rwire.Subject, program, action, resource, option string) (*exactDelegation, error) {
	name, err := asks.FirstUseAnswerResource(program, action, resource, option)
	if err != nil {
		return nil, asksservice.ErrResponderForbidden
	}
	grant := a.rights.policy.ReadRule(responder, asks.AnswerAction, name)
	if grant.Outcome == rwire.RuleReadOutcomeUnavailable {
		return nil, errors.New("asks: responder rights unavailable")
	}
	if grant.Outcome != rwire.RuleReadOutcomeFound || grant.Record == nil || !grant.Record.Rule.Permit || grant.Record.Expires == "" ||
		grant.Record.Rule.Resource != name || grant.Record.Rule.Action != asks.AnswerAction || grant.Record.Rule.Subject.Account != responder.Account || !identity.SameSubjectProgram(grant.Record.Rule.Subject.Program, responder.Program) {
		return nil, asksservice.ErrResponderForbidden // a delegation must expire
	}
	expires, err := time.Parse(time.RFC3339Nano, grant.Record.Expires)
	if err != nil || !time.Now().Before(expires) {
		return nil, asksservice.ErrResponderForbidden
	}
	return &exactDelegation{revision: grant.Revision, expires: expires}, nil
}

// peerPublisher is the publisher the platform verified for peer's code, as
// the Book would record it; a peer without code proof has none.
func peerPublisher(peer *identity.Peer) asks.Publisher {
	return requesterPublisher(peer)()
}

// admitFirstUse admits one question as the runtime, keyed by program, action
// and resource. A pending or answered question replays without a new one; a
// retired one lets the next generation of the key admit again. Paths or
// complete rights-valid targets are retained independently of display limits.
// publisher is called once,
// only when a new question is admitted, and its evidence is recorded with it
// (ASK-A6). It returns the id of the question pending for the target, or ""
// when none is: the gateway window holds a call open on it (INF-W10).
func (a *runtimeAsks) admitFirstUse(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string) string {
	if strings.HasPrefix(action, "abstraction.facade/command.") {
		return "" // the native owner admits its complete typed occurrence
	}
	// A bare input-profile question is refused here: only a consuming request
	// admits one, through admitPairedInput (INF-V4).
	if grants.FirstUseMode(action, resource) != rwire.PermissionFirstUseExact {
		return ""
	}
	if a.heldByAnother(ctx, subject, action, resource) {
		return ""
	}
	if id := a.changedProgramQuestion(subject.Program); id != "" {
		return id
	}
	if action == inference.ActionComplete {
		if permission, ok := a.providerCompletionPermission(firstUseSubject(subject), resource); ok {
			return a.admitPermissionPrepared(subject, publisher, permission)
		}
	}
	return a.admit(ctx, subject, publisher, action, resource)
}

// heldByAnother reports a target of an exclusive action, such as a receiver
// name, that another subject holds, or whose holder cannot be read. No
// question is admitted for it: an Allow could not be saved.
func (a *runtimeAsks) heldByAnother(ctx context.Context, subject rwire.Subject, action, resource string) bool {
	if a.rights == nil || a.rights.policy == nil || !a.rights.policy.Definitions.Exclusive(action) {
		return false
	}
	holder, held, err := a.rights.policy.ExclusiveHolder(ctx, subject.Account, action, resource)
	if err != nil {
		slog.Warn("asks: no question: the holder could not be read", "action", action, "resource", resource, "error", err)
		return true
	}
	if held && !identity.SameSubjectProgram(holder.Program, subject.Program) {
		slog.Info("asks: no question: another app holds the target", "action", action, "resource", resource,
			"program", subject.Program, "holder", holder.Program)
		return true
	}
	return false
}

// admitFirstUseFromExtension is admitFirstUse for a call a browser extension
// made through the gateway window, and admitPairedInput for the paired
// question such a call raised: the question targets the browser program the
// connection was bound to, and pins extension, which the question names
// beside the browser (inference ruling 39). Only the person answers it.
// paired is set for the paired question a consuming request raised; it then
// admits content.write on a paired resource alone, as admitPairedInput does.
// Without it, admission follows admitFirstUse: exact first-use actions only,
// and no bare input-profile question (INF-V4).
func (a *runtimeAsks) admitFirstUseFromExtension(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string, extension asks.ExtensionDisplay, paired bool) string {
	if identity.ValidOneBoxSubject(subject.Program) {
		return ""
	}
	if paired && (action != contentWriteAction || !grants.Paired(action, resource)) {
		return ""
	}
	if !paired && (strings.HasPrefix(action, "abstraction.facade/command.") || grants.FirstUseMode(action, resource) != rwire.PermissionFirstUseExact) {
		return ""
	}
	if !paired && a.heldByAnother(ctx, subject, action, resource) {
		return ""
	}
	if id := a.changedProgramQuestion(subject.Program); id != "" {
		return id
	}
	if action == inference.ActionComplete {
		if permission, ok := a.providerCompletionPermission(firstUseSubject(subject), resource); ok {
			return a.admitPermissionWith(context.Background(), subject, publisher, permission, nil, &extension)
		}
	}
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: subject.Account, Program: firstUseProgram(subject.Program), Action: action, Resource: resource})
	if err != nil {
		a.report(fmt.Errorf("asks: first-use target refused: %v", err))
		return ""
	}
	return a.admitPermissionWith(context.Background(), subject, publisher, permission, nil, &extension)
}

// admitPairedInput admits the first-use question on content.write for an
// input profile resource, which a consuming request of the same proven
// program raised, or for an output profile resource, which a call or job of
// that program was refused for want of (INF-V4, INF-S7). Its allow writes content.write and
// content.read on that resource (grants.FirstUseRules, authorizeResponder).
func (a *runtimeAsks) admitPairedInput(subject rwire.Subject, publisher func() asks.Publisher, resource string) string {
	if !grants.Paired(contentWriteAction, resource) {
		return ""
	}
	// A paired input is admitted from the runtime's own admission, which has no caller context.
	return a.admit(context.Background(), subject, publisher, contentWriteAction, resource)
}

func (a *runtimeAsks) admitPairedInputWithContext(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string) string {
	if !grants.Paired(contentWriteAction, resource) {
		return ""
	}
	return a.admitPreparedContext(ctx, subject, publisher, contentWriteAction, resource, nil)
}

// asksAgain decides, for an answered first-use question met by a fresh
// not_granted refusal, whether it is asked again (ASK-R2):
//   - allow, when its delegated effect applied or its complete operator effect
//     has durable rights-owned proof: the
//     refusal means the permit lapsed, revoked or expired. An allow whose
//     effect conflicted or failed keeps its record for explicit rule Retry.
//   - refuse, once firstUseRefuseInterval has passed since the answer: a
//     refuse means "not this time".
//   - never: not asked again; it stands as its deny rule.
func (a *runtimeAsks) asksAgain(record asks.Record) (bool, error) {
	switch record.Option {
	case "allow":
		if record.AnsweredBy != asks.AnsweredByResponder && a.rights != nil && a.rights.policy != nil {
			applied, err := a.rights.policy.AppliedFirstUseAllow(record.ID)
			if err != nil || applied {
				return applied, err
			}
			// The bounded receipts drop old answers. A saved permit that
			// still carries this answer and reads not_granted is stale
			// (a host registration it was bound to stopped serving): the
			// person is asked again, never told no question is waiting.
			return a.rights.policy.PermitCarriesAnswer(context.Background(), record.ID)
		}
		return a.applied.has(record.ID)
	case "refuse":
		return !record.Answered.IsZero() && clock.Since(record.Answered) >= firstUseRefuseInterval, nil
	}
	return false, nil
}

// stillNotGranted reads the current decision for the question's program,
// action and resource. A paired input or output question's allow wrote both
// content.write and content.read (INF-V4), so both are read: it is asked
// again when either reads not_granted and the other permitted or
// not_granted. Any other outcome, a denial or an unavailable read included,
// keeps the answered question.
func (a *runtimeAsks) permissionStillNotGranted(ctx context.Context, permission asks.PermissionRequest) bool {
	if a.rights == nil || a.rights.policy == nil {
		return false
	}
	lapsed := false
	for _, target := range permission.Targets {
		subject := rwire.Subject{Account: target.Account, Program: target.Program}
		switch a.rights.decide(ctx, subject, target.Action, target.Resource).Outcome {
		case rwire.DecisionOutcomeNotGranted:
			lapsed = true
		case rwire.DecisionOutcomePermitted:
		default:
			return false
		}
	}
	return lapsed
}

func (a *runtimeAsks) admit(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string) string {
	if action == ActionApplicationMessage {
		if a.rights == nil || a.rights.policy == nil || a.rights.applications == nil {
			return ""
		}
		// A box's display reads the directory's titles. It is resolved before
		// the directory is held.
		var box *asks.BoxDisplay
		if identity.ValidOneBoxSubject(subject.Program) {
			display := a.boxDisplay(subject.Program)
			box = &display
		}
		// A registration write between the preparation and the check, such
		// as the Turn on that follows a connect Allow, leaves the messaging
		// facts unpublished or changed. They are prepared again then, within
		// the caller's time, so the first message asks the person.
		for attempt := 1; ; attempt++ {
			id, again := a.admitMessage(ctx, subject, publisher, resource, box)
			if !again || attempt == partyRunSettles || ctx.Err() != nil {
				if again && ctx.Err() == nil {
					slog.Warn("asks: no question for a message: the messaging facts changed while they were read", "resource", resource, "attempts", attempt)
				}
				return id
			}
		}
	}
	return a.admitPreparedContext(ctx, subject, publisher, action, resource, nil)
}

// messageAdmitPrepared, when set, runs after admitMessage prepared the
// messaging facts and before it holds the directory: a test's stop point.
var messageAdmitPrepared func()

// admitMessage admits the first-use question on application.message for
// resource, a messaging agent's app. again is set when the messaging facts
// could not be prepared or changed before they were read.
func (a *runtimeAsks) admitMessage(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string, box *asks.BoxDisplay) (id string, again bool) {
	ctx, err := a.rights.policy.PrepareMetaHolderContext(ctx)
	if err != nil {
		return "", true
	}
	if messageAdmitPrepared != nil {
		messageAdmitPrepared()
	}
	d := a.rights.applications
	if !d.lock(ctx) {
		return "", false
	}
	defer d.unlock()
	name, ok := messageApplicationResource(resource)
	if !ok {
		return "", false
	}
	roles := d.roles.Load()
	if roles == nil || roles.messaging == nil || roles.messaging.current(ctx) != nil {
		return "", true
	}
	for _, agent := range roles.messaging.agents {
		if agent.name == name {
			return a.admitPreparedWith(subject, publisher, ActionApplicationMessage, resource, box), false
		}
	}
	return "", false
}

// firstUseKey is the admission key of the runtime's first-use question for
// one program, action and resource (ASK-R2).
func firstUseKey(program, action, resource string) string {
	sum := sha256.Sum256([]byte(program + "\x00" + action + "\x00" + resource))
	return "first-use:" + hex.EncodeToString(sum[:20])
}

// firstUseGenerationKey is key for a question asked again after its earlier
// generations were retired.
func firstUseGenerationKey(key string, generation int) string {
	if generation > 0 {
		return key + "." + strconv.Itoa(generation)
	}
	return key
}

func (a *runtimeAsks) admitPrepared(subject rwire.Subject, publisher func() asks.Publisher, action, resource string) string {
	return a.admitPreparedWith(subject, publisher, action, resource, nil)
}

// admitPreparedWith is admitPrepared with a boxed caller's display already
// resolved; nil resolves it when the question is admitted.
func (a *runtimeAsks) admitPreparedWith(subject rwire.Subject, publisher func() asks.Publisher, action, resource string, box *asks.BoxDisplay) string {
	return a.admitPreparedContext(context.Background(), subject, publisher, action, resource, box)
}

func (a *runtimeAsks) admitPreparedContext(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string, box *asks.BoxDisplay) string {
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: subject.Account, Program: firstUseProgram(subject.Program), Action: action, Resource: resource})
	if err != nil || a.rights == nil || subject.Account != a.rights.owner {
		a.report(fmt.Errorf("asks: first-use target refused: %v", err))
		return ""
	}
	return a.admitPermissionWith(ctx, subject, publisher, permission, box, nil)
}

func (a *runtimeAsks) admitPermissionPrepared(subject rwire.Subject, publisher func() asks.Publisher, permission asks.PermissionRequest) string {
	return a.admitPermissionWith(context.Background(), subject, publisher, permission, nil, nil)
}

type chatPermissionProof interface {
	ChatPermissionProofGuard() func() bool
	NoteStaleChatPermissionProof()
}

type permissionQuestionEdits interface {
	AskPermissionFrom(string, string, string, asks.PermissionRequest, listen.Seen, asks.Publisher) (asks.Record, string, error)
	AskPermissionFromBox(string, string, asks.PermissionRequest, listen.Seen, asks.Publisher, asks.BoxDisplay) (asks.Record, string, error)
	AskPermissionFromExtension(string, string, asks.PermissionRequest, listen.Seen, asks.Publisher, asks.ExtensionDisplay) (asks.Record, string, error)
	ReleaseAnsweredApplicationID(string, string, string, string) (bool, error)
}

// admitPermissionWith admits permission for subject. A boxed caller's
// question targets its app's boxes and pins box, or the display resolved
// from the box root when box is nil (ASK-B1). A browser extension's question
// pins extension (inference ruling 39).
func (a *runtimeAsks) admitPermissionWith(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, permission asks.PermissionRequest, box *asks.BoxDisplay, extension *asks.ExtensionDisplay, chat ...asks.ChatDisplay) string {
	if !asks.ValidPermissionRequest(permission) || a.rights == nil || subject.Account != a.rights.owner {
		return ""
	}
	// A boxed caller's question targets every box of its app (ASK-B1).
	for _, target := range permission.Targets {
		if target.Account != subject.Account || !questionAbout(target.Program, subject.Program) {
			return ""
		}
	}
	caller := subject.Program
	key := firstUsePermissionKey(permission)
	via := listen.Seen{Why: "admitted by the runtime after a not_granted decision"}
	var edits permissionQuestionEdits = a.book
	proof, marked := ctx.(chatPermissionProof)
	var guard func() bool
	if marked {
		guard = proof.ChatPermissionProofGuard()
	}
	evidence := asks.Publisher{}
	if guard != nil {
		edits = a.book.WithPermissionGuard(ctx, guard)
		if publisher != nil {
			evidence = publisher()
		}
	}
	for generation := 0; generation < maxFirstUseGenerations; generation++ {
		if ctx.Err() != nil {
			return ""
		}
		requestKey := firstUseGenerationKey(key, generation)
		record, outcome, err := a.book.ObserveApplication(a.scope, requestKey)
		if err == nil && outcome == "answered" {
			var ask bool
			// The refusal that called admit was decided before this
			// observation; an allow may have landed in between. The decision
			// is read again, and only a current not_granted releases.
			if ask, err = a.asksAgain(record); err == nil && ask && a.permissionStillNotGranted(ctx, permission) {
				var released bool
				if released, err = edits.ReleaseAnsweredApplicationID(a.scope, requestKey, record.ID, record.Option); err == nil {
					if guard != nil && !released {
						continue
					}
					if err = a.applied.remove(record.ID); err == nil {
						record, outcome, err = a.book.ObserveApplication(a.scope, requestKey)
					}
				}
			}
		}
		joined := err == nil && outcome != "unknown"
		if err == nil && outcome == "unknown" {
			if guard == nil && publisher != nil {
				evidence = publisher()
			}
			evidence = keepPathImage(ctx, subject, evidence)
			if identity.ValidOneBoxSubject(caller) {
				if box == nil {
					display := a.boxDisplay(caller)
					box = &display
				}
				record, outcome, err = edits.AskPermissionFromBox(a.scope, requestKey, permission, via, evidence, *box)
			} else if extension != nil {
				record, outcome, err = edits.AskPermissionFromExtension(a.scope, requestKey, permission, via, evidence, *extension)
			} else if len(chat) == 1 && guard == nil {
				record, outcome, err = a.book.AskPermissionAboutChat(a.scope, requestKey, permission, via, evidence, chat[0])
			} else {
				record, outcome, err = edits.AskPermissionFrom(a.scope, a.display, requestKey, permission, via, evidence)
			}
		}
		if err != nil {
			var stale interface{ StalePermissionCapture() }
			if guard != nil && errors.As(err, &stale) {
				proof.NoteStaleChatPermissionProof()
				return ""
			}
			a.report(err)
			return ""
		}
		if outcome != "gone" {
			if outcome == "invalid" || outcome == "conflict" {
				a.report(fmt.Errorf("asks: first-use admission %s", outcome))
				return ""
			}
			if !record.Pending() {
				// The app's own request joins the completion of a recorded
				// Allow within the request's lifetime.
				if recordedOperatorAllow(record) {
					select {
					case <-a.completeAllow(record.ID, rwire.Subject{}).done:
					case <-ctx.Done():
					}
				}
				return ""
			}
			if guard != nil && !guard() {
				proof.NoteStaleChatPermissionProof()
				return ""
			}
			if joined {
				noteJoinedAskerImage(record, publisher)
			}
			return record.ID
		}
	}
	return ""
}

// noteJoinedAskerImage logs a caller that joins a pending first-use question
// with another image than the one that asked. The first asker's image stands:
// the Allow pins it, and the joiner's image meets AppContinues at its next
// call.
func noteJoinedAskerImage(record asks.Record, publisher func() asks.Publisher) {
	if record.AskerImage == nil || publisher == nil {
		return
	}
	if joined := publisher().Image; joined != nil && joined.Digest != record.AskerImage.Digest {
		log.Printf("asks: %s joined question %s with another image (%.12s) than the one that asked (%.12s); the Allow pins the asking image",
			joined.Program, record.ID, joined.Digest, record.AskerImage.Digest)
	}
}

// firstUseAnswered reports whether the person answered subject's first-use
// question for action on resource: Allow, Not now or Never.
func (a *runtimeAsks) firstUseAnswered(subject rwire.Subject, action, resource string) (bool, error) {
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: subject.Account, Program: firstUseProgram(subject.Program), Action: action, Resource: resource})
	if err != nil {
		return false, err
	}
	key := firstUsePermissionKey(permission)
	for generation := 0; generation < maxFirstUseGenerations; generation++ {
		_, outcome, err := a.book.ObserveApplication(a.scope, firstUseGenerationKey(key, generation))
		if err != nil {
			return false, err
		}
		switch outcome {
		case "gone":
			continue
		case "answered":
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

// awaitQuestions holds a gateway window call whose refusal admitted the
// first-use questions ids (INF-W10). It returns true once every target of a
// pending or allowed question reads permitted, and false on a Block, once
// each question is answered otherwise or gone, or ctx ends. An answer and each committed
// rights change read the questions again; nothing polls. A question about
// another program than subject is not waited on.
// questionRecheckFirst and questionRecheckMax bound the doubling recheck of
// a question wait.
const (
	questionRecheckFirst = 250 * time.Millisecond
	questionRecheckMax   = 15 * time.Second
)

func (a *runtimeAsks) awaitQuestions(ctx context.Context, subject rwire.Subject, ids []string) bool {
	return a.awaitQuestionsChecking(ctx, subject, ids, nil)
}

func (a *runtimeAsks) awaitQuestionsChecking(ctx context.Context, subject rwire.Subject, ids []string, typed func(asks.TypedPermission) (bool, bool)) bool {
	if a == nil || a.rights == nil || a.rights.policy == nil || subject.Account != a.rights.owner || len(ids) == 0 {
		return false
	}
	wake := make(chan struct{}, 1)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	stop := a.rights.policy.OnChange(signal)
	defer stop()
	// The decisions after the wait read the program files again.
	defer identity.ForgetCallPrograms(ctx)
	// Each wait also ends on a doubling recheck, so an answer whose change
	// signal was missed is still read.
	recheck := questionRecheckFirst
	rechecked := false
	// asked holds the permission of each question this wait saw open. A
	// question withdrawn because the person's rules now decide it
	// (withdrawDecidedFirstUse) leaves the Book; the wait then answers by
	// that decision.
	asked := map[string]asks.PermissionRequest{}
	for {
		if ctx.Err() != nil {
			return false
		}
		open := false
		var pending []string
		for _, id := range ids {
			record, found, err := a.readPermissionQuestion(ctx, id)
			if err != nil {
				if ctx.Err() == nil {
					a.report(err)
				}
				return false
			}
			if !found {
				if permission, seen := asked[id]; seen {
					delete(asked, id)
					if permitted, denied := a.permissionWaitDecision(ctx, subject, permission); permitted || denied {
						return permitted
					}
				}
				continue
			}
			if target, ok := changedProgramTarget(record); ok && oasetup.SamePrograms(target.Program, subject.Program) {
				if record.Pending() {
					open = true
					pending = append(pending, id)
					continue
				}
				if record.AnsweredBy == asks.AnsweredByOperator && record.Option == "keep" {
					pin := a.rights.policy.PinOf(ctx, subject)
					if strings.EqualFold(strings.TrimPrefix(pin.Digest, "sha256:"), target.Image) {
						return true
					}
					open = true
				}
				continue
			}
			permission, ok := asks.PermissionForRecord(a.rights.owner, record)
			isTyped := record.TypedPermission != nil && typed != nil && record.TypedPermission.Effect.Subject == subject
			if !isTyped && (!ok || !questionAbout(permission.Targets[0].Program, subject.Program)) {
				continue
			}
			if record.Pending() || record.Option == "allow" {
				if !isTyped && ok {
					asked[id] = permission
				}
				var permitted, denied bool
				if isTyped {
					permitted, denied = typed(*record.TypedPermission)
				} else {
					permitted, denied = a.permissionWaitDecision(ctx, subject, permission)
				}
				if ctx.Err() != nil {
					return false
				}
				if permitted || denied {
					if rechecked {
						slog.Warn("asks: a question wait read its answer only on a recheck", "questions", ids, "permitted", permitted)
					}
					return permitted
				}
				// A saved Allow whose program now runs an image its pin does
				// not continue to decides nothing more: the wait ends as not
				// allowed, and the changed-program question asks about the
				// new image.
				if !isTyped && record.Option == "allow" && a.allowSavedOffImage(ctx, subject, permission) {
					slog.Info("asks: a question wait ends as not allowed: the program's image changed after its Allow was saved", "question", id, "program", subject.Program)
					return false
				}
				// An unanswered question may be settled by a saved rule/default;
				// an Allow's effect may still be waiting for its rights commit.
				open = true
				if record.Pending() {
					pending = append(pending, id)
				}
			}
		}
		if !open {
			return false
		}
		done := make(chan struct{})
		stops := make([]func(), 0, len(pending))
		for _, id := range pending {
			ch, stopWaiting := a.book.ObserveQuestionWait(id)
			stops = append(stops, stopWaiting)
			go func() {
				select {
				case <-ch:
					signal()
				case <-done:
				}
			}()
		}
		timer := time.NewTimer(recheck)
		rechecked = false
		select {
		case <-wake:
		case <-timer.C:
			rechecked = true
			recheck = min(recheck*2, questionRecheckMax)
		case <-ctx.Done():
		}
		timer.Stop()
		close(done)
		for _, stop := range stops {
			stop()
		}
	}
}

// confirmAllowedQuestions observes an operator Allow after the ordinary hold
// ended. The Book pin serializes this read with the Rights commit. A receipt
// proves that the answer took effect, and a current decision proves that the
// permit still holds. A pending or historical answer alone grants
// no further preflight.
func (a *runtimeAsks) confirmAllowedQuestions(ctx context.Context, subject rwire.Subject, ids []string, reason string) (bool, error) {
	if a == nil || a.rights == nil || a.rights.policy == nil || subject.Account != a.rights.owner {
		return false, nil
	}
	action, resource := inference.ActionComplete, ""
	if reason != "rights:not_granted" {
		name, named := strings.CutPrefix(reason, "credential:not_permitted:")
		if !named {
			return false, nil
		}
		resource = credentials.ResourceFor(name)
		if _, ok := credentials.ParseResource(resource); !ok {
			return false, nil
		}
		action = credentials.ActionApply
	}
	for _, id := range ids {
		allowed := false
		_, err := a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, scope string, _ []string) error {
			if scope != a.scope || record.Pending() || record.Option != "allow" || record.AnsweredBy != asks.AnsweredByOperator {
				return nil
			}
			permission, ok := asks.PermissionForRecord(a.rights.owner, record)
			if !ok || !slices.ContainsFunc(permission.Targets, func(target asks.PermissionTarget) bool {
				return target.Account == subject.Account && oasetup.SamePrograms(target.Program, subject.Program) &&
					target.Action == action && (resource == "" || target.Resource == resource)
			}) {
				return nil
			}
			if applied, err := a.rights.policy.AppliedFirstUseAllowContext(ctx, id); err != nil || !applied {
				return err
			}
			allowed, _ = a.permissionWaitDecision(ctx, subject, permission)
			return nil
		})
		if err != nil || allowed {
			return allowed, err
		}
	}
	return false, nil
}

// pendingQuestions returns, in order, the ids among ids whose first-use
// question is still pending and asks about subject's own program on this
// runtime's account (INF-W11). A question about another program, an
// answered or expired one, and an unknown id are left out.
func (a *runtimeAsks) pendingQuestions(subject rwire.Subject, ids []string) ([]string, error) {
	return a.pendingQuestionsContext(context.Background(), subject, ids)
}

func (a *runtimeAsks) readPermissionQuestion(ctx context.Context, id string) (record asks.Record, found bool, err error) {
	found, err = a.book.WithApplicationRecordContext(ctx, id, func(v asks.Record, _ string, _ []string) error {
		record = v
		return nil
	})
	return record, found, err
}

func (a *runtimeAsks) pendingQuestionsContext(ctx context.Context, subject rwire.Subject, ids []string) ([]string, error) {
	if a == nil || a.rights == nil || subject.Account != a.rights.owner {
		return nil, nil
	}
	var pending []string
	for _, id := range ids {
		if slices.Contains(pending, id) {
			continue
		}
		record, found, err := a.readPermissionQuestion(ctx, id)
		if err != nil {
			return nil, err
		}
		if !found || !record.Pending() {
			continue
		}
		// A typed service question (decideTypedAsking) asks about its
		// effect's subject.
		if typed := record.TypedPermission; typed != nil {
			if typed.Effect.Subject.Account == a.rights.owner && oasetup.SamePrograms(typed.Effect.Subject.Program, subject.Program) {
				pending = append(pending, id)
			}
			continue
		}
		permission, ok := asks.PermissionForRecord(a.rights.owner, record)
		if !ok || !questionAbout(permission.Targets[0].Program, subject.Program) {
			continue
		}
		pending = append(pending, id)
	}
	return pending, nil
}

// permissionWaitDecision reads the complete current decision without asking.
// A saved allow/default releases the wait; an explicit Block ends it at once.
// A target that is the waiting box's app is decided for that box, where a
// rule of the box's own overrides its app's (RIGHTS-B1).
func (a *runtimeAsks) permissionWaitDecision(ctx context.Context, waiting rwire.Subject, permission asks.PermissionRequest) (permitted, denied bool) {
	permitted = true
	for _, t := range permission.Targets {
		program := t.Program
		if t.Program != waiting.Program && questionAbout(t.Program, waiting.Program) {
			program = waiting.Program
		}
		switch a.rights.decide(ctx, rwire.Subject{Account: t.Account, Program: program}, t.Action, t.Resource).Outcome {
		case rwire.DecisionOutcomePermitted:
		case rwire.DecisionOutcomeDenied:
			return false, true
		default:
			permitted = false
		}
	}
	return permitted, false
}

// allowSavedOffImage reports whether every target of an answered Allow has
// its rule saved and waiting's program runs an image that has settled off
// its pin; the changed-program question is then raised. A rule still being
// saved or a read that does not answer reports false.
func (a *runtimeAsks) allowSavedOffImage(ctx context.Context, waiting rwire.Subject, permission asks.PermissionRequest) bool {
	for _, t := range permission.Targets {
		program := t.Program
		if t.Program != waiting.Program && questionAbout(t.Program, waiting.Program) {
			program = waiting.Program
		}
		if a.rights.policy.ReadRule(rwire.Subject{Account: t.Account, Program: program}, t.Action, t.Resource).Outcome != rwire.RuleReadOutcomeFound {
			return false
		}
	}
	return a.rights.policy.SettleChangedImage(ctx, waiting)
}

// requesterPublisher is the evidence of who signed the requesting program: the
// code the runtime bound for peer, and the image its process runs
// (rights.ObserveAsker), which the Allow pins. A decision that carries no
// peer records neither. The file at the program path is not evidence about
// the caller, which can place a signed file there for the moment of its
// refusal. Such a question keeps the image read at the path at admission
// (keepPathImage), which the Allow pins.
func requesterPublisher(peer *identity.Peer) func() asks.Publisher {
	return func() asks.Publisher {
		if peer == nil {
			return asks.Publisher{}
		}
		var evidence asks.Publisher
		if code, proof := peer.Code.Get(); proof > identity.ProofNone {
			evidence = asks.CodePublisher(code)
		}
		if image, ok := rights.ObserveAsker(peer, time.Now()); ok {
			evidence.Image = image
		}
		return evidence
	}
}

// keepPathImage adds to evidence without an image the image read at
// subject's path at admission (rights.ObserveAskerAtPath). The publisher
// and display fields of evidence stay as they are.
func keepPathImage(ctx context.Context, subject rwire.Subject, evidence asks.Publisher) asks.Publisher {
	if evidence.Image != nil {
		return evidence
	}
	if image, ok := rights.ObserveAskerAtPath(ctx, subject, time.Now()); ok {
		evidence.Image = image
	}
	return evidence
}

// decisionBudget is the least time one in-process decision has. A caller
// deadline with more time remaining bounds the decision instead
// (budget.Within), so a person's call is decided under load. A policy read
// normally takes milliseconds. The config and logging Go clients wait their
// DefaultTimeout, two seconds, by default, and the budget leaves the service
// time to answer unavailable inside that wait.
const decisionBudget = rights.DecisionReadBudget

// undatedDecisionBudget bounds a decision whose caller set no deadline: a
// received call that states no budget gives its permission checks the
// default call budget (ipc_default_call_budget_ms). The call itself runs on.
const undatedDecisionBudget = listen.DefaultFrameTimeout

// ownedBackgroundWork marks a context of OA's own background work, which no
// caller waits on: its decisions run until the work's own end.
type ownedBackgroundWork struct{}

// withOwnedBackgroundWork marks ctx as OA's own background work.
func withOwnedBackgroundWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownedBackgroundWork{}, true)
}

// decisionStep is one decision's context: the caller's deadline, at least
// decisionBudget; undatedDecisionBudget for a caller without one; and the
// work's own end for OA's background work without a deadline.
func decisionStep(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); !ok && ctx.Value(ownedBackgroundWork{}) != nil {
		return context.WithCancel(ctx)
	}
	return budget.Within(ctx, decisionBudget, undatedDecisionBudget)
}

// decide reads one decision within the caller's deadline, at least decisionBudget. A
// decision that does not read in time is unavailable. Nothing is cached.
func (r *runtimeRights) decide(ctx context.Context, subject rwire.Subject, action, resource string) rwire.Decision {
	decision, _ := r.decideNoted(ctx, subject, action, resource)
	return decision
}

// decideNoted is decide that also reports whether the elevated-callers
// default permitted the decision.
func (r *runtimeRights) decideNoted(ctx context.Context, subject rwire.Subject, action, resource string) (rwire.Decision, bool) {
	ctx, cancel := decisionStep(ctx)
	defer cancel()
	ctx, note := r.bindCaller(ctx, subject)
	decision := r.servingStanding(ctx, subject, action, resource, r.policy.DecideContext(ctx, subject, action, resource))
	permitted := decision.Outcome == rwire.DecisionOutcomePermitted
	r.admitted(note, permitted, subject, action, resource)
	return decision, permitted && note.covered.Load()
}

// Require decides through the in-process policy, within decisionBudget. A
// not_granted decision on a spending action also admits the first-use
// question; the call is refused all the same, at once.
func (r *runtimeRights) Require(ctx context.Context, peer *identity.Peer, action, resource string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = rights.WithBoundPeer(ctx, peer)
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		return err
	}
	decision, question := r.decideAskingForQuestion(ctx, subject, peer, action, resource)
	inference.AskedFrom(ctx).Add(question)
	if decision.Outcome != rwire.DecisionOutcomePermitted {
		return pendingFirstUseRefusal(&enforce.DecisionError{Outcome: decision.Outcome.String(), PolicyRevision: decision.PolicyRevision}, action, question)
	}
	return nil
}

var _ host.QuietDecider = (*runtimeRights)(nil)

// RequireQuietly is Require without the first-use question: a decision read
// only to find a deny (host.QuietDecider) asks the person nothing.
func (r *runtimeRights) RequireQuietly(ctx context.Context, peer *identity.Peer, action, resource string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = rights.WithBoundPeer(ctx, peer)
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		return err
	}
	decision := r.decide(ctx, subject, action, resource)
	if decision.Outcome != rwire.DecisionOutcomePermitted {
		return &enforce.DecisionError{Outcome: decision.Outcome.String(), PolicyRevision: decision.PolicyRevision}
	}
	return nil
}

// decideAsking is decide for a subject a service already bound, admitting the
// first-use question on not_granted. The question's publisher is the code of
// the peer the service bound subject from, which ctx carries
// (inference.WithPeer). A decision without that peer records no publisher.
func (r *runtimeRights) decideAsking(ctx context.Context, subject rwire.Subject, action, resource string) rwire.Decision {
	return r.decideAskingFor(ctx, subject, boundPeer(ctx, subject), action, resource)
}

// boundPeer is the peer ctx carries when it binds subject. A peer that binds
// another subject, or none, is not evidence about subject. The subject a peer
// binds is its route's: the gateway window's for a loopback peer, the native
// service's for any other.
func boundPeer(ctx context.Context, subject rwire.Subject) *identity.Peer {
	peer := inference.PeerFromContext(ctx)
	if !peerBinds(peer, subject) {
		return nil
	}
	return peer
}

// peerBinds reports whether peer binds subject on its route: the gateway
// window's for a loopback peer, the native service's for any other.
func peerBinds(peer *identity.Peer, subject rwire.Subject) bool {
	if peer == nil {
		return false
	}
	bindSubject := inferenceservice.SubjectFromPeer
	if peer.Transport == identity.TransportLoopback {
		bindSubject = gateway.LoopbackSubject
	}
	bound, err := bindSubject(peer)
	return err == nil && bound.Account == subject.Account && bound.Program == subject.Program
}

// decideAskingFor is decideAsking with the peer the subject was bound from,
// whose code is the question's publisher.
func (r *runtimeRights) decideAskingFor(ctx context.Context, subject rwire.Subject, peer *identity.Peer, action, resource string) rwire.Decision {
	decision, question := r.decideAskingForQuestion(ctx, subject, peer, action, resource)
	inference.AskedFrom(ctx).Add(question)
	return decision
}

func (r *runtimeRights) decideAskingForQuestion(ctx context.Context, subject rwire.Subject, peer *identity.Peer, action, resource string) (rwire.Decision, string) {
	decision := r.decide(ctx, subject, action, resource)
	if decision.Outcome == rwire.DecisionOutcomeNotGranted {
		if caller, marked := ctx.(interface{ ChatDecisionCallerCurrent() bool }); marked && !caller.ChatDecisionCallerCurrent() {
			return decision, ""
		}
		if r.silencedTurnedOff(ctx, subject.Program) {
			return decision, ""
		}
		if r.awaitBook != nil {
			if cause := r.awaitBook(ctx); cause != nil {
				// A closed Book asks nothing: the request reads unavailable,
				// to be tried again, in place of a refusal.
				bookClosedRefusals.Do(func() {
					slog.Warn("asks: first use reads unavailable while the Book takes no question", "cause", cause.Error())
				})
				return rwire.Decision{Outcome: rwire.DecisionOutcomeUnavailable}, ""
			}
		}
		question := r.askFirstUse(ctx, subject, peer, action, resource)
		if question != "" {
			return decision, question
		}
		if ctx.Err() != nil {
			// The caller's time ended while it waited for a recorded
			// Allow's save: the request is not ready, never refused.
			return rwire.Decision{Outcome: rwire.DecisionOutcomeUnavailable}, ""
		}
		// No question is open: an Allow the person recorded may have been
		// saved while the request joined its completion. The rules decide
		// again; a No or a taken-back answer reads as the rules hold it.
		return r.decide(ctx, subject, action, resource), ""
	}
	return decision, ""
}

// bookClosedRefusals logs the first request a closed Book reads unavailable
// once per run.
var bookClosedRefusals sync.Once

func (r *runtimeRights) askFirstUse(ctx context.Context, subject rwire.Subject, peer *identity.Peer, action, resource string) string {
	if r.firstUse == nil {
		return ""
	}
	publisher := requesterPublisher(peer)
	var extension *asks.ExtensionDisplay
	// Only a verified browser can display the requesting extension.
	if e, ok := inference.ExtensionFromContext(ctx); ok && r.firstUseExtension != nil {
		if display, ok := r.extensionDisplay(subject.Program, e.Origin, publisher()); ok {
			extension = &display
		}
	}
	if name, ok := strings.CutPrefix(resource, "host:"); ok && action == inference.ActionComplete && r.firstUseHost != nil {
		if _, selected := enforce.ExpectedHostBinding(ctx, name); selected {
			return r.firstUseHost(ctx, subject, publisher, resource, extension)
		}
	}
	if proof, marked := ctx.(chatPermissionProof); marked && proof.ChatPermissionProofGuard() != nil {
		return ""
	}
	if extension != nil {
		return r.firstUseExtension(ctx, subject, publisher, action, resource, *extension, false)
	}
	return r.firstUse(ctx, subject, publisher, action, resource)
}

// askInput is inference.Config.AskInput: a consuming request of s (image edit,
// vision or a video job for input:image; transcription for input:audio) was
// refused for want of a grant. When the program holds neither a denial nor
// both rights on that input profile, the paired first-use question is
// admitted for the same program; its publisher is the code of the peer the
// request was bound from (INF-V4). An unavailable decision asks nothing.
func (r *runtimeRights) askInput(ctx context.Context, s inference.Subject, profile string) {
	r.askPaired(ctx, s, inference.InputResource(profile))
}

// askOutput is called by runtimeContent.prepareWrite: a call or job of s was
// refused for want of writing and reading back its output under an output
// profile (image, speech or video). When the program holds neither a denial nor both rights on
// output:<profile>, the paired first-use question is admitted for the same
// program; its answer covers only outputs the program's own work produced,
// since a generated output is read back only by the account and program its
// provenance names (INF-V4, INF-S7).
func (r *runtimeRights) askOutput(ctx context.Context, s inference.Subject, profile string) {
	r.askPaired(ctx, s, "output:"+profile)
}

// askPaired admits the paired first-use question on resource for s, unless
// s already holds both rights on it or a denial of either; an unavailable
// decision asks nothing.
func (r *runtimeRights) askPaired(ctx context.Context, s inference.Subject, resource string) {
	inference.AskedFrom(ctx).Add(r.askPairedQuestion(ctx, s, resource))
}

func (r *runtimeRights) askPairedQuestion(ctx context.Context, s inference.Subject, resource string) string {
	if r == nil || r.pairedInput == nil || !grants.Paired(contentWriteAction, resource) {
		return ""
	}
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	granted := 0
	for _, action := range []string{contentWriteAction, contentReadAction} {
		switch r.decide(ctx, subject, action, resource).Outcome {
		case rwire.DecisionOutcomePermitted:
			granted++
		case rwire.DecisionOutcomeNotGranted:
		default:
			return ""
		}
	}
	if granted == 2 {
		return ""
	}
	if proof, marked := ctx.(chatPermissionProof); marked && proof.ChatPermissionProofGuard() != nil {
		if r.pairedInputWithContext == nil {
			return ""
		}
		return r.pairedInputWithContext(ctx, subject, requesterPublisher(boundPeer(ctx, subject)), resource)
	}
	if e, ok := inference.ExtensionFromContext(ctx); ok && r.firstUseExtension != nil {
		publisher := requesterPublisher(boundPeer(ctx, subject))
		if display, ok := r.extensionDisplay(subject.Program, e.Origin, publisher()); ok {
			return r.firstUseExtension(ctx, subject, publisher, contentWriteAction, resource, display, true)
		}
	}
	return r.pairedInput(subject, requesterPublisher(boundPeer(ctx, subject)), resource)
}

// nativeAdmissionQuestions recognizes the private collector/frame association
// made by the native service. Job preparation and gateway collectors own other
// waits; a deadline, copied peer or collector alone cannot transfer ownership.
func (r *runtimeRights) nativeAdmissionQuestions(ctx context.Context, subject rwire.Subject) *inference.Asked {
	if r == nil || r.awaitQuestions == nil || ctx.Err() != nil || ctx.Done() == nil {
		return nil
	}
	asked := inference.AskedFrom(ctx)
	if asked == nil {
		return nil
	}
	frame, ok := ctx.Value(asked).(*listen.FramedCall)
	if !ok || frame == nil || ctx.Done() != frame.WaitContext().Done() {
		return nil
	}
	peer := boundPeer(ctx, subject)
	if peer == nil || peer.Transport == identity.TransportLoopback {
		return nil
	}
	bound, err := frame.Peer()
	if err != nil {
		return nil
	}
	actual, err := inferenceservice.SubjectFromPeer(bound)
	if err != nil || actual.Account != subject.Account || actual.Program != subject.Program {
		return nil
	}
	return asked
}

// decideInference is inference.Config.Decide. A native or window caller's ctx
// carries the peer its route bound. The remote route carries none.
func (r *runtimeRights) decideInference(ctx context.Context, s inference.Subject, action, resource string) (string, error) {
	if call, ok := ctx.Value(incomingRemoteKey{}).(incomingRemoteCall); ok {
		if r == nil || !call.matchesSubject(r.owner, s.Account, s.Program) {
			return rwire.DecisionOutcomeForbidden.String(), nil
		}
		return r.decideRemote(ctx, call.peer, call.admission(ctx), action, resource, call.minimum).Outcome.String(), nil
	}
	if remote.ValidSubjectProgram(s.Program) {
		return rwire.DecisionOutcomeUnavailable.String(), nil
	}
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	if inference.PreloadAdmission(ctx) {
		return r.decide(ctx, subject, action, resource).Outcome.String(), nil
	}
	return r.decideAsking(ctx, subject, action, resource).Outcome.String(), nil
}

// awaitNativeQuestions is composed only on the native service host. The
// collector and exact framed lifetime remain the authority to own this wait.
func (r *runtimeRights) awaitNativeQuestions(ctx context.Context, s inference.Subject, ids []string) (bool, error) {
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	// The binding is the admitting frame's; ctx is the service's bounded
	// hold within it (INF-W11).
	admitting := inferenceservice.AdmissionContext(ctx)
	if r.nativeAdmissionQuestions(admitting, subject) == nil {
		return false, errors.New("native admission binding unavailable")
	}
	retry := r.awaitQuestions(ctx, subject, ids)
	if err := admitting.Err(); err != nil {
		return false, err
	}
	if ctx.Err() != nil {
		return false, nil
	}
	if r.nativeAdmissionQuestions(admitting, subject) == nil {
		return false, errors.New("native admission binding unavailable")
	}
	return retry, nil
}

func (r *runtimeRights) confirmNativeAllowedQuestions(ctx context.Context, s inference.Subject, ids []string, reason string) (bool, error) {
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	admitting := inferenceservice.AdmissionContext(ctx)
	collected := r.nativeAdmissionQuestions(admitting, subject)
	if collected == nil || !slices.Equal(ids, collected.IDs()) {
		return false, errors.New("native admission binding unavailable")
	}
	if r.confirmAllowedQuestions == nil {
		return false, nil
	}
	confirmed, err := r.confirmAllowedQuestions(ctx, subject, ids, reason)
	if err != nil || ctx.Err() != nil {
		return false, err
	}
	if r.nativeAdmissionQuestions(admitting, subject) == nil {
		return false, errors.New("native admission binding unavailable")
	}
	return confirmed, nil
}

// pendingNativeQuestions is composed only on the native service hosts. It
// names the refused admission's questions still pending about the caller
// once the bounded hold released no retry; the caller waits for the person
// through asks permission@1 ObserveQuestion (INF-W11).
func (r *runtimeRights) pendingNativeQuestions(ctx context.Context, s inference.Subject, ids []string) ([]string, error) {
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	if r.nativeAdmissionQuestions(inferenceservice.AdmissionContext(ctx), subject) == nil {
		return nil, errors.New("native admission binding unavailable")
	}
	if r.pendingQuestionsContext == nil {
		return nil, nil
	}
	return r.pendingQuestionsContext(ctx, subject, ids)
}

// bindFullToolsQuestions lets a sender's or receiver's removal withdraw its
// open full-tools questions, so a later Allow has nothing to answer. It also
// makes every Rights decision, the served one included, count no full-tools
// rule of a removed sender, a retired chat or a removed receiving app while
// it is still being removed.
func (a *runtimeAsks) bindFullToolsQuestions() {
	r := a.rights
	if r.policy != nil {
		r.policy.Revoking = func(subject rwire.Subject, action, resource string) bool {
			return action == grants.ApplicationMessageFullToolsAction &&
				(r.fullToolsPendingFor(subject.Account, resource) || r.receiverRemovalPending(subject.Program) || r.fullTools.unreadProgram(subject.Program))
		}
	}
	a.rights.fullToolsQuestions = func(match func(subject, resource string) bool) {
		withdrawn, err := a.book.WithdrawPendingPermissions(a.rights.owner, func(p asks.PermissionRequest) bool {
			return slices.ContainsFunc(p.Targets, func(t asks.PermissionTarget) bool {
				return t.Action == grants.ApplicationMessageFullToolsAction && match(t.Program, t.Resource)
			})
		})
		if err != nil {
			slog.Warn("asks: the removed app's open full-tools questions could not be withdrawn", "error", err)
		}
		for _, record := range withdrawn {
			slog.Info("asks: full-tools question withdrawn with its app", "question_id", record.ID)
		}
	}
}

// programDisplayTitle is the name a person reads for program: its
// registration's display title, else the program's file name.
func (a *runtimeAsks) programDisplayTitle(ctx context.Context, program string) string {
	if d := a.rights.applications; d != nil {
		if title, err := d.applicationTitleForProgram(ctx, program); err == nil && title != "" {
			return title
		}
	}
	return strings.TrimSuffix(filepath.Base(program), filepath.Ext(program))
}

// applicationDisplayTitle is the name a person reads for the registered
// application name, else the name itself.
func (a *runtimeAsks) applicationDisplayTitle(name string) string {
	if d := a.rights.applications; d != nil {
		if title := d.applicationTitle(name); title != "" {
			return title
		}
	}
	return name
}

// markAnswers has every operator answer the book records carry the rights
// audit chain's head, the place LaterDecision orders the answer at.
func markAnswers(book *asks.Book, policy *rights.DecisionPolicy) {
	book.SetAuditSeq(func() (uint64, string, error) { return policy.AuditMark(context.Background()) })
}
