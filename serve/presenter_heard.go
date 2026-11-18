package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// presenterHeardWithin is how long after the runtime starts its presenter
// may hold its claim without asking for its questions.
const presenterHeardWithin = time.Minute

// presenterClaimHeld reports whether this account's installed presenter
// holds its claim in this session; nil where no presenter claim exists.
var presenterClaimHeld func() bool

// watchPresenterHeard logs once when, after within, a presenter holds this
// account's claim and has never asked for its questions: questions would
// then wait without anyone to show them. It arms one timer and stops with
// ctx.
func watchPresenterHeard(ctx context.Context, within time.Duration, held, asked func() bool, logf func(string, ...any)) {
	if held == nil || asked == nil {
		return
	}
	timer := time.NewTimer(within)
	go func() {
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			if !asked() && held() {
				logf("the question presenter holds this account's claim but has not asked for its questions within %s; questions wait until it does", within)
			}
		}
	}()
}

func logPresenterHeard(format string, args ...any) {
	slog.Warn(fmt.Sprintf(format, args...))
}
