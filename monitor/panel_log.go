package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go/grants"
	logging "github.com/openabstractions/abstraction-logging/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// panelProgram is the name the Panel claims at hop 0 of its own records.
const panelProgram = "OpenAbstractions Panel"

// panelLog is the Panel's own logging, adopted through NewDefaultHandler over
// the Panel's Machine. The first record resolves abstraction.logging/sink@1;
// with no runtime that record fails with the resolution error and goes nowhere
// else [LOG-S11]. A runtime that is still answering when bind stops waiting
// keeps the handler, whose queue delivers the record once it is bound. Records
// queue in the handler, which retries and rebinds when the service disappears
// [LOG-S12], and its counts are the sink state the page shows.
type panelLog struct {
	// machine resolves the sink; nil uses panelMachine.
	machine    resolution.ServiceResolver
	mu         sync.Mutex
	handler    *logging.Handler
	bindError  string
	transition string
	changedAt  time.Time
}

// panelSinkState is the Panel's own sink as LOG-S13 counts it.
type panelSinkState struct {
	Adopted    bool   `json:"adopted"`
	State      string `json:"state"`
	BindError  string `json:"bindError,omitempty"`
	Accepted   uint64 `json:"accepted"`
	Dropped    uint64 `json:"dropped"`
	Written    uint64 `json:"written"`
	Failed     uint64 `json:"failed"`
	Abandoned  uint64 `json:"abandoned"`
	Queued     int    `json:"queued"`
	Failing    bool   `json:"failing"`
	LastError  string `json:"lastError,omitempty"`
	Transition string `json:"transition,omitempty"`
	ChangedAt  string `json:"changedAt,omitempty"`
}

func (l *panelLog) bind(ctx context.Context) (*logging.Handler, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handler != nil {
		return l.handler, nil
	}
	machine := l.machine
	if machine == nil {
		if shared := sharedPanelHandler(); shared != nil {
			l.bindError = ""
			l.handler = shared
			return shared, nil
		}
		machine = panelMachine()
	}
	handler := logging.NewDefaultHandler(&logging.Options{
		Program: panelProgram,
		Machine: machine,
		OnFailure: func(err error, c logging.AsyncCounts) {
			l.note(fmt.Sprintf("service unreachable (%v); %d queued, %d dropped", err, c.Queued, c.Dropped))
		},
		OnOverflow: func(c logging.AsyncCounts) {
			l.note(fmt.Sprintf("queue full, dropping newest records; %d queued, %d dropped", c.Queued, c.Dropped))
		},
		OnRecovery: func(c logging.AsyncCounts) { l.note(fmt.Sprintf("delivering again; %d dropped", c.Dropped)) },
	})
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := handler.Check(bounded); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		l.bindError = err.Error()
		return nil, err
	}
	l.bindError = ""
	l.handler = handler
	return l.handler, nil
}

// note keeps the latest transition and reports it on standard error, as the
// default reporter would.
func (l *panelLog) note(transition string) {
	//unchecked: a failed write to stderr has no fallback destination
	fmt.Fprintln(os.Stderr, "abstraction.logging: "+transition)
	l.mu.Lock()
	l.transition, l.changedAt = transition, time.Now()
	l.mu.Unlock()
}

// record logs one Panel event at level with string attributes.
func (l *panelLog) record(ctx context.Context, level slog.Level, message string, attrs map[string]string) error {
	handler, err := l.bind(ctx)
	if err != nil {
		return err
	}
	record := slog.NewRecord(time.Now(), level, message, 0)
	for k, v := range attrs {
		record.AddAttrs(slog.String(k, v))
	}
	return handler.Handle(ctx, record)
}

func (l *panelLog) state() panelSinkState {
	l.mu.Lock()
	handler, bindError, transition, changedAt := l.handler, l.bindError, l.transition, l.changedAt
	l.mu.Unlock()
	state := panelSinkState{BindError: bindError, Transition: transition}
	if !changedAt.IsZero() {
		state.ChangedAt = changedAt.Format(time.RFC3339)
	}
	if handler == nil {
		state.State = "not bound"
		if bindError != "" {
			state.State = "resolution failed"
		}
		return state
	}
	c := handler.Counts()
	state.Adopted, state.Accepted, state.Dropped, state.Written, state.Failed, state.Abandoned = true, c.Accepted, c.Dropped, c.Written, c.Failed, c.Abandoned
	state.Queued, state.Failing, state.LastError = c.Queued, c.Failing, c.LastError
	state.State = "delivering"
	if c.Failing {
		state.State = "failing"
	}
	return state
}

// close drains the queue within ctx.
func (l *panelLog) close(ctx context.Context) {
	l.mu.Lock()
	handler := l.handler
	l.handler = nil
	l.mu.Unlock()
	if handler != nil && handler != sharedPanelHandler() {
		//unchecked: best-effort drain on shutdown; nothing left running to report a close failure to
		_, _ = handler.Close(ctx)
	}
}

// logAction records one change the person asked the Panel to make. It never
// carries URLs, settings values or rule contents; a failure to log is shown in
// the Panel's sink state and does not stop the action.
func (p *servicePanel) logAction(ctx context.Context, action string, attrs map[string]string) {
	all := map[string]string{"panel.action": action}
	for k, v := range attrs {
		all[k] = v
	}
	//unchecked: a failure to log is shown in the Panel's sink state and does not stop the action, per the comment above
	_ = p.log.record(ctx, slog.LevelInfo, "panel action", all)
}

func permissionCompletionFailure(result presentResult) map[string]string {
	typed := result.TypedAnswered
	if typed == nil || typed.Decision.Outcome != askclient.OperatorDecisionOutcomeAnswered ||
		typed.Decision.Record == nil || typed.Decision.Record.Option != "allow" {
		return nil
	}
	outcome := "unconfirmed"
	if result.Err == nil && typed.Edit != nil {
		switch typed.Edit.Outcome {
		case rightsclient.PolicyEditOutcomeApplied:
			return nil
		case rightsclient.PolicyEditOutcomeConflict, rightsclient.PolicyEditOutcomeInvalid,
			rightsclient.PolicyEditOutcomeForbidden, rightsclient.PolicyEditOutcomeUnavailable:
			outcome = typed.Edit.Outcome.String()
		}
	}
	attrs := map[string]string{"permission.stage": "effect", "permission.outcome": outcome}
	if class := grants.PermissionErrorClass(result.Err); class != "" {
		attrs["permission.error"] = class
	}
	if typed.NotSaved {
		attrs["question.outcome"] = "not_applied"
	}
	id := typed.Decision.Record.ID
	if len(id) == 32 {
		if _, err := hex.DecodeString(id); err == nil {
			attrs["question.id"] = id
		}
	}
	return attrs
}

func (l *panelLog) writePermissionCompletions(ctx context.Context, pending <-chan map[string]string) {
	defer func() {
		drain, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		l.close(drain)
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case attrs, ok := <-pending:
			if !ok {
				return
			}
			//unchecked: diagnostics use the existing best-effort sink and do not change the answer or result
			_ = l.record(ctx, slog.LevelWarn, "native permission completion", attrs)
		}
	}
}
