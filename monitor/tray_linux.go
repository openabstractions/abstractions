package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
)

// Linux presents only generic text because this entry cannot prove the
// desktop is unlocked. The notification server controls visibility.
type linuxGenericNoticeSession struct{}

func (linuxGenericNoticeSession) Unlocked() bool           { return true }
func (linuxGenericNoticeSession) Changed() <-chan struct{} { return nil }

func runBackground() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var surface notificationSurface
	var observers sync.WaitGroup
	if address, err := dbus.ParseAddress(dbus.SessionBusAddress()); err == nil {
		desktop := &linuxNotificationSurface{ctx: ctx, address: address, native: map[[2]string]linuxNativeNotification{},
			actions: make(chan linuxNoticeAction, linuxBusSignals)}
		surface = desktop
		observers.Go(func() { observeLinuxNoticeActions(ctx, desktop, launchLinuxQuestions) })
		defer desktop.resetLocked() // All observers have returned before releasing the connection.
	}
	// The Book remains observable when there is no usable desktop bus. Each
	// failed live notice uses the ordinary single Activity/WARN path.
	observers.Go(func() {
		observeNotifications(ctx, newNotificationPresenter(ctx, surface), linuxGenericNoticeSession{})
	})
	observeLinuxQuestions(ctx, newNotificationPresenter(ctx, surface))
	cancel()
	observers.Wait()
	return nil
}

func observeLinuxNoticeActions(ctx context.Context, desktop *linuxNotificationSurface, openQuestions func() error) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case action := <-desktop.actions:
			if desktop.consumeQuestionAction(action) && ctx.Err() == nil {
				if err := openQuestions(); err != nil {
					slog.Warn("the desktop question notice could not open Questions", "component", "background", "cause", err)
				}
			}
		}
	}
}

func linuxQuestionsCommand(program string, binding *explicitRuntime) *exec.Cmd {
	args := []string{"-page", "questions", "-quiet"}
	if binding != nil {
		args = append(args, "-addr", "127.0.0.1:0")
		args = append(args, explicitRuntimeArgs(binding)...)
	}
	return exec.Command(program, args...)
}

func launchLinuxQuestions() error {
	program, err := panelExecutable()
	if err != nil {
		return err
	}
	command := linuxQuestionsCommand(program, panelExplicit)
	if err := command.Start(); err != nil {
		return err
	}
	go command.Wait() //unchecked: the child's own opener reports its error
	return nil
}

func observeLinuxQuestions(ctx context.Context, presenter *notificationPresenter) {
	var operator *askclient.Operator
	var cursor string
	degraded := false
	group := linuxQuestionGroup{pending: map[linuxQuestionOccurrence]bool{}}
	for ctx.Err() == nil {
		var err error
		if operator == nil {
			read, cancel := context.WithTimeout(ctx, trayCallBudget)
			operator, err = resolveTrayOperator(read, panelMachine())
			cancel()
		}
		var page askclient.OccurrenceChangePage
		if err == nil {
			page, err = operator.ObserveContext(ctx, cursor, observeWaitMS(ctx))
			if err == nil && page.Outcome != askclient.OperatorPageOutcomePage && page.Outcome != askclient.OperatorPageOutcomeGap {
				err = errObserveRefused{page.Outcome}
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			operator = nil
			if !degraded {
				degraded = true
				slog.Info("desktop question notices: waiting for the local runtime", "component", "panel")
			}
			if waitForRuntime(ctx, nil) != nil {
				return
			}
			continue
		}
		degraded = false
		if page.Outcome == askclient.OperatorPageOutcomeGap || page.Next == "" {
			cursor = ""
			presenter.syncLinuxQuestion("", time.Time{})
			continue
		}
		group.apply(page.Changes, cursor == "", presenter.now())
		presenter.syncLinuxQuestion(group.displayedID, group.expires)
		cursor = page.Next
	}
}

type linuxQuestionOccurrence struct {
	kind askclient.OccurrenceKind
	id   string
}

type linuxQuestionGroup struct {
	pending     map[linuxQuestionOccurrence]bool
	displayedID string
	expires     time.Time
}

// Observe reports Questions, typed permissions and choices. A generic notice
// needs only the pending group, without reading any question or option data.
func (g *linuxQuestionGroup) apply(changes []askclient.OccurrenceChange, snapshot bool, now time.Time) {
	if snapshot {
		clear(g.pending)
	}
	for _, change := range changes {
		switch change.Kind {
		case askclient.OccurrenceKindQuestion, askclient.OccurrenceKindPermission, askclient.OccurrenceKindChoice:
		default:
			continue
		}
		occurrence := linuxQuestionOccurrence{kind: change.Kind, id: change.ID}
		if change.State != askclient.OccurrenceStatePending {
			delete(g.pending, occurrence)
			continue
		}
		if len(g.pending) == 0 {
			g.displayedID = "question:" + change.ID
			g.expires = now.Add(notificationPopupWindow)
		}
		g.pending[occurrence] = true
	}
	if len(g.pending) == 0 {
		g.displayedID = ""
	}
}

// A pending question group is presented once, with the diagnostic anchored
// to its first observed Book occurrence. Nothing on this path can answer it.
func (p *notificationPresenter) syncLinuxQuestion(id string, expires time.Time) {
	p.mu.Lock()
	now := p.now()
	live := map[string]bool{}
	if id != "" && now.Before(expires) {
		live[id] = true
		if _, shown := p.shown[id]; !shown {
			p.showCurrentLocked(shownNotification{ID: id, Group: linuxQuestionsGroup, Token: id, Expires: expires}, now)
		}
	}
	p.finishNativeSyncLocked(live, now)
}
