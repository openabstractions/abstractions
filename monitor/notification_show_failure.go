package main

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

var (
	errNotificationSurfaceUnavailable = errors.New("native notification surface unavailable")
	errNotificationSurfaceDisabled    = errors.New("native notifications are disabled")
)

func (p *notificationPresenter) show(n shownNotification) error {
	if p.surface == nil {
		return errNotificationSurfaceUnavailable
	}
	return p.surface.Show(n)
}

type notificationShowFailure struct {
	line                   applicationActivity
	expires, retry         time.Time
	saved, warned, writing bool
}

func newNotificationShowFailure(id string, now, expires time.Time, err error) *notificationShowFailure {
	outcome := "The native notification could not be shown"
	switch {
	case errors.Is(err, errNotificationSurfaceUnavailable):
		outcome = "Native notifications are unavailable"
	case errors.Is(err, errNotificationSurfaceDisabled):
		outcome = "Native notifications are turned off"
	}
	return &notificationShowFailure{expires: expires, line: applicationActivity{
		At: now.UnixMilli(), App: "OpenAbstractions", What: "Notification", Outcome: outcome,
		EventKey: "notification-show:" + notificationGroup(id),
	}}
}

// Retain the original diagnostic while the Activity owner is unavailable.
// This retry is independent of the next native Show result.
func (p *notificationPresenter) recordShowFailure(failure *notificationShowFailure) {
	ctx, cancel := context.WithTimeout(p.ctx, trayCallBudget)
	defer cancel()
	added, err := p.showActivity.append(ctx, failure.line)
	p.mu.Lock()
	warn := !failure.warned && (err != nil || added)
	failure.saved, failure.writing = err == nil, false
	failure.warned = failure.warned || warn
	failure.retry = p.now().Add(trayCallBudget)
	p.mu.Unlock()
	if warn {
		outcome := failure.line.Outcome
		if err != nil {
			outcome += " and the Activity entry is pending"
		}
		slog.Warn(outcome)
	}
}
