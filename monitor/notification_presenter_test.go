package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"encoding/json"
	"encoding/xml"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

type fakeToastSurface struct {
	shown   []shownNotification
	removed []string
}

func (s *fakeToastSurface) Show(n shownNotification) error { s.shown = append(s.shown, n); return nil }
func (s *fakeToastSurface) Remove(id, group string) error {
	s.removed = append(s.removed, id)
	return nil
}

func postedRecord(t *testing.T, id, token string, posted time.Time) asksapi.NotificationRecord {
	t.Helper()
	program := filepath.Join(t.TempDir(), "poster.exe")
	return asksapi.NotificationRecord{ID: id, Asker: "poster.exe", Program: program, State: asksapi.NotificationStatePosted, AdmittedMs: posted.UnixMilli(), PostedMs: posted.UnixMilli(), Presentation: token,
		Request: asksapi.NotificationRequest{Title: "Download finished", Body: "a <b> & c", ExpiresMs: posted.Add(time.Hour).UnixMilli(), Delivery: asksapi.NotificationDeliveryNow,
			Actions: []asksapi.NotificationAction{{ID: "load", Title: "Load now", Activation: asksapi.NotificationActivationApp}}}}
}

// ASK-N7: a posted record is shown once per token, a later token replaces it
// quietly, a locked session shows nothing new, and an ended record is removed.
func TestNotificationPresenterSync(t *testing.T) {
	surface := &fakeToastSurface{}
	p := newNotificationPresenter(context.Background(), surface)
	now := time.Now()
	p.now = func() time.Time { return now }
	record := postedRecord(t, "a1", "t1", now)
	p.sync([]asksapi.NotificationRecord{record}, false, nil)
	if len(surface.shown) != 0 {
		t.Fatal("a locked session shows nothing new")
	}
	p.sync([]asksapi.NotificationRecord{record}, true, nil)
	p.sync([]asksapi.NotificationRecord{record}, true, nil)
	if len(surface.shown) != 1 || surface.shown[0].Silently || surface.shown[0].Sender != "poster" || surface.shown[0].Token != "t1" {
		t.Fatalf("shown once with its sender: %+v", surface.shown)
	}
	record.Presentation = "t2"
	p.sync([]asksapi.NotificationRecord{record}, true, nil)
	if len(surface.shown) != 2 || !surface.shown[1].Silently || surface.shown[1].Token != "t2" {
		t.Fatalf("a new token replaces the item quietly: %+v", surface.shown)
	}
	old := postedRecord(t, "a2", "t1", now.Add(-time.Hour))
	old.Request.ExpiresMs = now.Add(time.Minute).UnixMilli()
	record.State = asksapi.NotificationStateActed
	p.sync([]asksapi.NotificationRecord{record, old}, true, nil)
	if len(surface.removed) != 1 || surface.removed[0] != "a1" {
		t.Fatalf("an ended record is removed: %+v", surface.removed)
	}
	if last := surface.shown[len(surface.shown)-1]; last.ID != "a2" || !last.Silently {
		t.Fatal("an old notification first seen goes to the center quietly", last)
	}
}

// ASK-O18: observed changes keep sync's semantics. The present replaces what
// the presenter knew, a changed record replaces its item, an ended or removed
// record's item goes, and a locked session's new items show after a session
// change.
func TestNotificationPresenterAppliesObservedChanges(t *testing.T) {
	surface := &fakeToastSurface{}
	p := newNotificationPresenter(context.Background(), surface)
	now := time.Now()
	p.now = func() time.Time { return now }
	first := postedRecord(t, "a1", "t1", now)
	second := postedRecord(t, "a2", "t1", now)
	page := func(records []asksapi.NotificationRecord, removed ...string) asksapi.NotificationChangePage {
		return asksapi.NotificationChangePage{Outcome: askclient.OperatorPageOutcomePage, Records: records, Removed: removed, Next: "n"}
	}
	p.apply(page([]asksapi.NotificationRecord{first}), true, false, nil)
	if len(surface.shown) != 0 {
		t.Fatal("a locked session shows nothing new")
	}
	p.resync(true, nil)
	if len(surface.shown) != 1 || surface.shown[0].ID != "a1" || surface.shown[0].Silently {
		t.Fatalf("the unlock shows what the lock held back: %+v", surface.shown)
	}
	p.apply(page([]asksapi.NotificationRecord{second}), false, true, nil)
	if len(surface.shown) != 2 || surface.shown[1].ID != "a2" || len(surface.removed) != 0 {
		t.Fatalf("a change adds its record and keeps the others: %+v removed %v", surface.shown, surface.removed)
	}
	first.Presentation = "t2"
	p.apply(page([]asksapi.NotificationRecord{first}), false, true, nil)
	if len(surface.shown) != 3 || surface.shown[2].Token != "t2" || !surface.shown[2].Silently {
		t.Fatalf("a new token replaces the item quietly: %+v", surface.shown)
	}
	first.State = asksapi.NotificationStateActed
	p.apply(page([]asksapi.NotificationRecord{first}, "a2"), false, true, nil)
	if len(surface.removed) != 2 || !slices.Contains(surface.removed, "a1") || !slices.Contains(surface.removed, "a2") {
		t.Fatalf("an ended and a removed record are removed: %v", surface.removed)
	}
	p.apply(page([]asksapi.NotificationRecord{second}), false, true, nil)
	p.apply(page(nil), true, true, nil)
	if len(surface.removed) != 3 || surface.removed[2] != "a2" {
		t.Fatalf("an empty present removes every item: %v", surface.removed)
	}
}

// ASK-N2: the toast names the service-recorded sender in the attribution
// line, escapes the app's text and adds OA's Turn off.
func TestToastDocumentEscapesAndAttributes(t *testing.T) {
	n := shownNotification{ID: "a1", Token: "t&1", Title: `Title "x" <y>`, Body: "a <b> & c", Sender: "Pretend Lemonade",
		Actions: []asksapi.NotificationAction{{ID: "load|now", Title: "Load <now>", Activation: asksapi.NotificationActivationApp}}}
	doc := toastDocument(n)
	if err := xml.Unmarshal([]byte(doc), new(struct{})); err != nil {
		t.Fatalf("not well-formed: %v\n%s", err, doc)
	}
	for _, want := range []string{`placement="attribution">From Pretend Lemonade</text>`, `placement="contextMenu"`, "Turn off notifications from Pretend Lemonade", "a &lt;b&gt; &amp; c"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("missing %q in %s", want, doc)
		}
	}
	click, ok := parseNotificationClick(notificationClickArgs("a1", "load|now", "t&1", false))
	if !ok || click.ID != "a1" || click.Action != "load|now" || click.Token != "t&1" || click.TurnOff {
		t.Fatal(click, ok)
	}
	if off, ok := parseNotificationClick(notificationClickArgs("a1", "", "t", true)); !ok || !off.TurnOff || off.Action != "" {
		t.Fatal(off, ok)
	}
	if _, ok := parseNotificationClick("other:id=a1"); ok {
		t.Fatal("foreign arguments must be refused")
	}
}

// fakeNotificationOperator is notification-operator@1 as the Panel reaches
// it: through the generated client and dispatcher (notificationOperatorOver).
type fakeNotificationOperator struct {
	asksapi.NotificationOperator
	record    asksapi.NotificationRecord
	acted     []string
	outcome   asksapi.NotificationDecisionOutcome
	withdrawn []string
}

func notificationOperatorOver(h asksapi.NotificationOperator) *asksapi.NotificationOperatorClient {
	return asksapi.NewNotificationOperatorClient(&asksapi.NotificationOperatorDispatcher{Handler: h})
}

func (f *fakeNotificationOperator) ListNotifications(string, int64) (asksapi.NotificationPage, error) {
	return asksapi.NotificationPage{Outcome: asksapi.OperatorPageOutcomePage, Records: []asksapi.NotificationRecord{f.record}, Complete: true}, nil
}
func (f *fakeNotificationOperator) ReadNotification(id string) (asksapi.NotificationRead, error) {
	r := f.record
	return asksapi.NotificationRead{Outcome: asksapi.OperatorQuestionOutcomeFound, Record: &r}, nil
}
func (f *fakeNotificationOperator) Act(id, action, token string) (asksapi.NotificationDecision, error) {
	f.acted = append(f.acted, action+"/"+token)
	r := f.record
	r.Result = &asksapi.NotificationResult{ID: id, State: asksapi.NotificationStateActed, Action: action}
	return asksapi.NotificationDecision{Outcome: f.outcome, Record: &r}, nil
}
func (f *fakeNotificationOperator) Dismiss(string) (asksapi.NotificationDecision, error) {
	return asksapi.NotificationDecision{Outcome: asksapi.NotificationDecisionOutcomeGone}, nil
}
func (f *fakeNotificationOperator) WithdrawProgram(program string) (asksapi.NotificationDecision, error) {
	f.withdrawn = append(f.withdrawn, program)
	return asksapi.NotificationDecision{Outcome: asksapi.NotificationDecisionOutcomeWithdrawn, Count: 1}, nil
}

type fakeTurnOffRules struct{ set []rightsclient.PolicyRule }

func (f *fakeTurnOffRules) ListPolicyContext(context.Context, string, int64) (rightsclient.PolicyPage, error) {
	return rightsclient.PolicyPage{Outcome: rightsclient.PolicyPageOutcomePage, Revision: "r1"}, nil
}
func (f *fakeTurnOffRules) SetRuleForContext(_ context.Context, _ string, rule rightsclient.PolicyRule, _ time.Duration, _ string) (rightsclient.PolicyEdit, error) {
	f.set = append(f.set, rule)
	return rightsclient.PolicyEdit{Outcome: rightsclient.PolicyEditOutcomeApplied}, nil
}

// ASK-N4, ASK-N6: a click carries its token; a body click acts on Open
// Activity and opens that operation; Turn off blocks and withdraws; an
// expired record's item is removed.
func TestNotificationClicks(t *testing.T) {
	record := postedRecord(t, "a1", "t1", time.Now())
	record.Request.OperationID = "op-1"
	record.Request.Actions = append(record.Request.Actions, asksapi.NotificationAction{ID: "open", Title: "Open", Activation: asksapi.NotificationActivationOpenActivity})
	operator := &fakeNotificationOperator{record: record, outcome: asksapi.NotificationDecisionOutcomeActed}
	rules := &fakeTurnOffRules{}
	surface := &fakeToastSurface{}
	var opened []string
	clicks := notificationClicks{
		operator: func(context.Context) (*asksapi.NotificationOperatorClient, error) {
			return notificationOperatorOver(operator), nil
		},
		rules:    func(context.Context) (notificationRules, string, error) { return rules, "S-1-5-21-1", nil },
		activity: func(id string) error { opened = append(opened, id); return nil },
		surface:  surface, budget: time.Second,
	}
	ctx := context.Background()
	if err := clicks.handle(ctx, notificationClickArgs("a1", "load", "t1", false)); err != nil || len(opened) != 0 || operator.acted[0] != "load/t1" {
		t.Fatal("an app action is recorded with its token and opens nothing", err, opened, operator.acted)
	}
	if err := clicks.handle(ctx, notificationClickArgs("a1", "", "t1", false)); err != nil || len(opened) != 1 || opened[0] != "op-1" || operator.acted[1] != "open/t1" {
		t.Fatal("a body click acts on Open Activity and opens its operation", err, opened, operator.acted)
	}
	// A Turn off writes the person's rule, so it needs the shown token: a
	// stale item from another showing and arguments another process made up
	// record nothing and only remove the item (confused-deputy check).
	surface.removed = nil
	for _, args := range []string{notificationClickArgs("a1", "", "t0-earlier-showing", true), "oa-notification:id=a1&off=1"} {
		if err := clicks.handle(ctx, args); err != nil || len(rules.set) != 0 || len(operator.withdrawn) != 0 {
			t.Fatal("a Turn off without the shown token records nothing", args, err, rules.set, operator.withdrawn)
		}
	}
	if len(surface.removed) != 2 {
		t.Fatal("a refused Turn off removes the item", surface.removed)
	}
	if err := clicks.handle(ctx, notificationClickArgs("a1", "", "t1", true)); err != nil || len(rules.set) != 1 || rules.set[0].Permit || rules.set[0].Action != notificationPostAction || rules.set[0].Subject.Program != record.Program || len(operator.withdrawn) != 1 {
		t.Fatal("Turn off blocks the program and withdraws its notifications", err, rules.set, operator.withdrawn)
	}
	operator.outcome = asksapi.NotificationDecisionOutcomeExpired
	surface.removed = nil
	if err := clicks.handle(ctx, notificationClickArgs("a1", "load", "t1", false)); err != nil || len(surface.removed) != 1 {
		t.Fatal("an expired notification's item is removed", err, surface.removed)
	}
	if err := clicks.handle(ctx, "garbage"); err == nil {
		t.Fatal("unreadable click arguments are refused")
	}
}

// silentSession is an unlocked session that never changes.
type silentSession struct{}

func (silentSession) Unlocked() bool           { return true }
func (silentSession) Changed() <-chan struct{} { return nil }

// A runtime that took the notification observe and never answers ends the
// attempt at observeAttempt; the loop reads the runtime as unavailable and
// observes again, without end.
func TestNotificationObserveEndsWhenTheRuntimeNeverAnswers(t *testing.T) {
	bound := testWait(t)
	attempt := observeAttempt
	observeAttempt = bound / 20
	t.Cleanup(func() { observeAttempt = attempt })
	taken := make(chan string, 8)
	done := make(chan struct{})
	defer close(done)
	silent := listen.FrameClient{Endpoint: "silent-runtime", Dialer: func(context.Context, string) (net.Conn, error) {
		side, server := net.Pipe()
		go func() {
			defer server.Close()
			frame, err := listen.ReadFrameFrom(server, 1<<20)
			if err != nil {
				return
			}
			var call struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(frame, &call)
			taken <- call.Method
			<-done
		}()
		return side, nil
	}}
	resolve := resolveNotificationObserver
	resolveNotificationObserver = func(context.Context) (*asksapi.NotificationOperatorClient, error) {
		return asksapi.NewNotificationOperatorClient(silent), nil
	}
	t.Cleanup(func() { resolveNotificationObserver = resolve })
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		observeNotifications(ctx, newNotificationPresenter(ctx, &fakeToastSurface{}), silentSession{})
	}()
	for n := range 2 {
		select {
		case method := <-taken:
			if method != "Observe" {
				t.Fatalf("the loop sent %s, want Observe", method)
			}
		case <-ctx.Done():
			t.Fatalf("observe %d never reached the runtime: the previous attempt did not end", n+1)
		}
	}
	cancel()
	<-ended
}
