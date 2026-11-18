package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The session presenter shows application notifications natively (ASK-N7).
// It follows them through notification-operator@1 Observe (ASK-O18), shows
// each posted one once per presentation token, removes native items whose occurrence ended, and
// sends each click back with the token it was shown with. It holds no
// durable state: the service record decides every outcome.

// notificationPopupWindow is how recently a notification must have been
// posted for a presenter that first sees it to pop it up; an older one goes
// to the notification center quietly.
const notificationPopupWindow = 10 * time.Minute

// notificationTurnOffWhy is the reason a person's Turn off records.
const notificationTurnOffWhy = "turned off from a notification"

const (
	notificationPostAction   = grants.NotificationPostAction
	notificationPostResource = grants.NotificationPostResource
)

// shownNotification is everything a native surface draws for one record.
type shownNotification struct {
	ID       string
	Group    string
	Token    string
	Title    string
	Body     string
	Sender   string
	Actions  []asksapi.NotificationAction
	Expires  time.Time
	Silently bool
}

// notificationSurface is one platform's native notification center.
type notificationSurface interface {
	Show(n shownNotification) error
	Remove(id, group string) error
}

// notificationPresenter tracks what this process has on screen.
type notificationPresenter struct {
	ctx     context.Context
	surface notificationSurface
	now     func() time.Time
	mu      sync.Mutex
	// shown maps a record ID to the token and group it was shown with.
	shown map[string]shownKey
	// Failed draws can retry. Report each live occurrence only once.
	failed       map[string]*notificationShowFailure
	showActivity applicationActivityLog
	// posted is every posted notification as the observed changes left it,
	// in the order they were first observed.
	posted []asksapi.NotificationRecord
}

type shownKey struct{ token, group string }

func newNotificationPresenter(ctx context.Context, surface notificationSurface) *notificationPresenter {
	return &notificationPresenter{ctx: ctx, surface: surface, now: time.Now, shown: map[string]shownKey{}, failed: map[string]*notificationShowFailure{}}
}

// notificationGroup groups one program's notifications natively; the group
// names no program in visible text.
func notificationGroup(program string) string {
	sum := sha256.Sum256([]byte(program))
	return hex.EncodeToString(sum[:8])
}

// senderName is the service-recorded sender in the presenter's naming rule.
func senderName(record asksapi.NotificationRecord, names *programTitler) string {
	publisher := trayPublisher{Names: names, Prompt: true}
	if record.PublisherTrusted {
		publisher.Subject, publisher.Trusted = record.Publisher, true
		publisher.Description, publisher.OriginalName = record.ProgramDescription, record.ProgramOriginalName
	}
	return programDisplayName(publisher, record.Program)
}

// apply takes one observation: each changed record as it stands and the ids
// no longer retained. present is an observation from an empty cursor, which
// holds every scheduled and posted notification and replaces what the
// presenter knew. It then syncs the native surface with every posted record.
func (p *notificationPresenter) apply(changes asksapi.NotificationChangePage, present, unlocked bool, names *programTitler) {
	p.mu.Lock()
	if present {
		p.posted = nil
	}
	for _, record := range changes.Records {
		p.posted = slices.DeleteFunc(p.posted, func(known asksapi.NotificationRecord) bool { return known.ID == record.ID })
		if record.State == asksapi.NotificationStatePosted {
			p.posted = append(p.posted, record)
		}
	}
	for _, id := range changes.Removed {
		p.posted = slices.DeleteFunc(p.posted, func(known asksapi.NotificationRecord) bool { return known.ID == id })
	}
	posted := slices.Clone(p.posted)
	p.mu.Unlock()
	p.sync(posted, unlocked, names)
}

// resync shows what a locked session held back, after a session change.
func (p *notificationPresenter) resync(unlocked bool, names *programTitler) {
	p.mu.Lock()
	posted := slices.Clone(p.posted)
	p.mu.Unlock()
	p.sync(posted, unlocked, names)
}

// sync shows each posted record not yet shown with its current token, and
// removes the native item of each record that ended or left the list. A
// locked session shows nothing new.
func (p *notificationPresenter) sync(records []asksapi.NotificationRecord, unlocked bool, names *programTitler) {
	p.mu.Lock()
	live := map[string]bool{}
	now := p.now()
	for _, record := range records {
		if record.State != asksapi.NotificationStatePosted || record.Request.ExpiresMs <= now.UnixMilli() {
			continue
		}
		live[record.ID] = true
		group := notificationGroup(record.Program)
		previous, seen := p.shown[record.ID]
		if seen && previous.token == record.Presentation || !unlocked {
			continue
		}
		posted := time.UnixMilli(record.PostedMs)
		n := shownNotification{ID: record.ID, Group: group, Token: record.Presentation, Title: record.Request.Title, Body: record.Request.Body,
			Sender: senderName(record, names), Actions: record.Request.Actions, Expires: time.UnixMilli(record.Request.ExpiresMs),
			// A replacement after a runtime restart, or an old notification
			// this presenter first sees, goes to the center quietly.
			Silently: seen || p.now().Sub(posted) > notificationPopupWindow}
		p.showCurrentLocked(n, now)
	}
	p.finishNativeSyncLocked(live, now)
}

func (p *notificationPresenter) showCurrentLocked(n shownNotification, now time.Time) {
	if err := p.show(n); err != nil {
		if p.failed[n.ID] == nil && now.Before(n.Expires) {
			p.failed[n.ID] = newNotificationShowFailure(n.ID, now, n.Expires, err)
		}
		return
	}
	p.shown[n.ID] = shownKey{token: n.Token, group: n.Group}
}

// finishNativeSyncLocked releases the presenter lock before writing Activity.
func (p *notificationPresenter) finishNativeSyncLocked(live map[string]bool, now time.Time) {
	for id, key := range p.shown {
		if live[id] {
			continue
		}
		if err := p.surface.Remove(id, key.group); err != nil {
			slog.Warn("notification {id} removal: {cause}", "component", "panel", "id", id, "cause", err)
		}
		delete(p.shown, id)
	}
	var failures []*notificationShowFailure
	for id, failure := range p.failed {
		if !live[id] && (failure.saved || !now.Before(failure.expires)) {
			delete(p.failed, id)
		} else if !failure.saved && !failure.writing && !now.Before(failure.retry) {
			failure.writing = true
			failures = append(failures, failure)
		}
	}
	p.mu.Unlock()
	for _, failure := range failures {
		p.recordShowFailure(failure)
	}
}

// Click arguments carry the record ID, the chosen action and the token. A
// body click names no action; Turn off is its own flag.
const notificationClickPrefix = "oa-notification:"

func notificationClickArgs(id, action, token string, turnOff bool) string {
	v := url.Values{"id": {id}, "t": {token}}
	if action != "" {
		v.Set("a", action)
	}
	if turnOff {
		v.Set("off", "1")
	}
	return notificationClickPrefix + v.Encode()
}

type notificationClick struct {
	ID, Action, Token string
	TurnOff           bool
}

func parseNotificationClick(args string) (notificationClick, bool) {
	raw, ok := strings.CutPrefix(args, notificationClickPrefix)
	if !ok || len(raw) > 1024 {
		return notificationClick{}, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil || v.Get("id") == "" {
		return notificationClick{}, false
	}
	return notificationClick{ID: v.Get("id"), Action: v.Get("a"), Token: v.Get("t"), TurnOff: v.Get("off") == "1"}, true
}

// notificationRules is the part of the Rights operator Turn off uses.
type notificationRules interface {
	ListPolicyContext(ctx context.Context, cursor string, limit int64) (rightsclient.PolicyPage, error)
	SetRuleForContext(ctx context.Context, expected string, rule rightsclient.PolicyRule, ttl time.Duration, why string) (rightsclient.PolicyEdit, error)
}

// notificationClicks carries out clicks against the service.
type notificationClicks struct {
	operator    func(context.Context) (*asksapi.NotificationOperatorClient, error)
	rules       func(context.Context) (notificationRules, string, error)
	activity    func(operationID string) error
	application func(context.Context, asksapi.NotificationRecord, string) error
	surface     notificationSurface
	budget      time.Duration
}

// handle carries out one click (ASK-N4). A body click acts on the
// notification's Open Activity action when it offers one and otherwise only
// closes the item. Turn off writes the person's block, then withdraws the
// program's live notifications.
func (c notificationClicks) handle(ctx context.Context, args string) error {
	click, ok := parseNotificationClick(args)
	if !ok {
		return errors.New("a notification click with unreadable arguments")
	}
	ctx, cancel := context.WithTimeout(ctx, c.budget)
	defer cancel()
	operator, err := c.operator(ctx)
	if err != nil {
		return err
	}
	read, err := operator.WithContext(ctx).ReadNotification(click.ID)
	if err != nil {
		return err
	}
	if read.Record == nil {
		return fmt.Errorf("notification %s is %s", click.ID, read.Outcome)
	}
	record := *read.Record
	group := notificationGroup(record.Program)
	if click.TurnOff {
		// Turn off writes the person's rule, so it needs the token this
		// record was shown with, as Act does (ASK-N4). A stale item or
		// arguments another process made up record nothing; the item goes.
		if record.Presentation == "" || !hmac.Equal([]byte(click.Token), []byte(record.Presentation)) {
			return c.surface.Remove(record.ID, group)
		}
		if err := c.turnOff(ctx, operator, record.Program); err != nil {
			return err
		}
		return c.surface.Remove(record.ID, group)
	}
	action := click.Action
	if action == "" {
		for _, a := range record.Request.Actions {
			if a.Activation == asksapi.NotificationActivationOpenActivity {
				action = a.ID
				break
			}
		}
		if action == "" {
			return nil
		}
	}
	decision, err := operator.WithContext(ctx).Act(click.ID, action, click.Token)
	if err != nil {
		return err
	}
	switch decision.Outcome {
	case asksapi.NotificationDecisionOutcomeActed:
		if decision.Record != nil && decision.Record.Result != nil && decision.Record.Result.Action == action {
			for _, a := range record.Request.Actions {
				if a.ID == action && a.Activation == asksapi.NotificationActivationApp && c.application != nil {
					return c.application(ctx, *decision.Record, action)
				}
				if a.ID == action && a.Activation == asksapi.NotificationActivationOpenActivity && c.activity != nil {
					return c.activity(record.Request.OperationID)
				}
			}
		}
		return nil
	case asksapi.NotificationDecisionOutcomeExpired, asksapi.NotificationDecisionOutcomeGone, asksapi.NotificationDecisionOutcomeUnknown:
		return c.surface.Remove(click.ID, group)
	}
	return fmt.Errorf("notification %s action %s: %s", click.ID, action, decision.Outcome)
}

// turnOff writes the person's block on program's notifications at the
// current policy revision, retrying only when another edit moved it first.
func (c notificationClicks) turnOff(ctx context.Context, operator *asksapi.NotificationOperatorClient, program string) error {
	rules, account, err := c.rules(ctx)
	if err != nil {
		return err
	}
	rule := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: account, Program: program}, Action: notificationPostAction, Resource: notificationPostResource, Permit: false}
	applied := false
	for attempt := 0; attempt < 3 && !applied; attempt++ {
		page, err := rules.ListPolicyContext(ctx, "", 1)
		if err != nil {
			return err
		}
		if page.Outcome != rightsclient.PolicyPageOutcomePage {
			return fmt.Errorf("the permission list is %s", page.Outcome)
		}
		edit, err := rules.SetRuleForContext(ctx, page.Revision, rule, 0, notificationTurnOffWhy)
		if err != nil {
			return err
		}
		switch edit.Outcome {
		case rightsclient.PolicyEditOutcomeApplied:
			applied = true
		case rightsclient.PolicyEditOutcomeConflict:
		default:
			return fmt.Errorf("the permission service answered %s", edit.Outcome)
		}
	}
	if !applied {
		return errors.New("the permissions kept changing while turning notifications off")
	}
	_, err = operator.WithContext(ctx).WithdrawProgram(program)
	return err
}

// dismiss records the person's close of notice id, without a time limit of
// its own: a call cut off, or a runtime that could not read or write its
// book, waits for the runtime and closes the notice again. It ends with ctx.
func (c notificationClicks) dismiss(ctx context.Context, id string) error {
	return retryAnswerCall(ctx, nil, id, func() (error, bool, error) {
		operator, err := c.operator(ctx)
		if err != nil {
			return err, callCutOff(err), err
		}
		decision, err := operator.WithContext(ctx).Dismiss(id)
		if err != nil {
			return err, callCutOff(err), err
		}
		return nil, decision.Outcome == asksapi.NotificationDecisionOutcomeUnavailable, nil
	})
}

// panelNotificationClicks resolves the runtime's services for each click.
func panelNotificationClicks(surface notificationSurface) notificationClicks {
	return notificationClicks{
		operator: func(ctx context.Context) (*asksapi.NotificationOperatorClient, error) {
			return panelMachine().ResolveAsksNotificationOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		},
		rules: func(ctx context.Context) (notificationRules, string, error) {
			_, subject, err := panelApplicationReads{}.resolve(ctx)
			if err != nil {
				return nil, "", err
			}
			operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
			return operator, subject.Account, err
		},
		activity:    launchActivityPanel,
		application: activatePanelApplicationNotification,
		surface:     surface,
		budget:      10 * time.Second,
	}
}

// notificationSession is the person's session as notifications read it.
type notificationSession interface {
	Unlocked() bool
	Changed() <-chan struct{}
}

// resolveNotificationObserver resolves notification-operator@1, whose Observe
// is the feed observeNotifications follows.
var resolveNotificationObserver = func(ctx context.Context) (*asksapi.NotificationOperatorClient, error) {
	return panelMachine().ResolveAsksNotificationOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// observeNotifications keeps the native surface in step with the service
// until ctx ends: it waits on notification-operator Observe (ASK-O18) for
// each change and shows what a locked session held back once the session
// changes.
func observeNotifications(ctx context.Context, presenter *notificationPresenter, session notificationSession) {
	var operator *asksapi.NotificationOperatorClient
	cursor := ""
	degraded := false
	for ctx.Err() == nil {
		changed := session.Changed()
		var err error
		if operator == nil {
			read, cancel := context.WithTimeout(ctx, trayCallBudget)
			operator, err = resolveNotificationObserver(read)
			cancel()
		}
		var changes asksapi.NotificationChangePage
		sessionMoved := false
		if err == nil {
			wait, cancel := untilSessionChange(ctx, changed)
			changes, err = operator.WithContext(wait).Observe(cursor, observeWaitMS(wait))
			// An attempt the runtime never answered reads as the runtime
			// unavailable, not as a change of the session.
			sessionMoved = errors.Is(wait.Err(), context.Canceled)
			cancel()
		}
		if err == nil && changes.Outcome != askclient.OperatorPageOutcomePage && changes.Outcome != askclient.OperatorPageOutcomeGap {
			err = errObserveRefused{changes.Outcome}
		}
		switch {
		case ctx.Err() != nil:
			return
		case sessionMoved:
			presenter.resync(session.Unlocked(), machineProgramTitler(ctx))
			continue
		case err != nil:
			operator = nil
			if !degraded {
				degraded = true
				slog.Warn("runtime unavailable; waiting for it: {cause}", "component", "notifications", "cause", err)
			}
			if waitForRuntime(ctx, changed) != nil {
				return
			}
			continue
		case changes.Outcome == askclient.OperatorPageOutcomeGap:
			cursor = ""
			continue
		}
		if degraded {
			degraded = false
			slog.Info("notifications: runtime available", "component", "panel")
		}
		presenter.apply(changes, cursor == "", session.Unlocked(), machineProgramTitler(ctx))
		cursor = changes.Next
	}
}

// toastText escapes text for a toast document.
func toastText(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return ""
	}
	return b.String()
}

// toastAttr escapes an attribute value.
func toastAttr(s string) string {
	return strings.NewReplacer(`"`, "&quot;").Replace(toastText(s))
}

// toastDocument is the ToastGeneric document for one notification: the
// app's title and body, the service-recorded sender in the attribution line
// the app cannot write (ASK-N2), its actions, and OA's Turn off in the
// context menu.
func toastDocument(n shownNotification) string {
	doc := `<toast launch="` + toastAttr(notificationClickArgs(n.ID, "", n.Token, false)) + `" activationType="foreground"><visual><binding template="ToastGeneric">` +
		`<text hint-maxLines="1">` + toastText(n.Title) + `</text>`
	if n.Body != "" {
		doc += `<text>` + toastText(n.Body) + `</text>`
	}
	doc += `<text placement="attribution">` + toastText("From "+n.Sender) + `</text></binding></visual><actions>`
	for _, a := range n.Actions {
		doc += `<action content="` + toastAttr(a.Title) + `" arguments="` + toastAttr(notificationClickArgs(n.ID, a.ID, n.Token, false)) + `" activationType="foreground"/>`
	}
	return doc + `<action content="` + toastAttr("Turn off notifications from "+n.Sender) + `" arguments="` +
		toastAttr(notificationClickArgs(n.ID, "", n.Token, true)) + `" placement="contextMenu" activationType="foreground"/></actions></toast>`
}
