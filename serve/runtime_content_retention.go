package main

import (
	"context"
	"sync/atomic"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
)

type contentRetentionPlan struct {
	next    time.Time
	holder  bool
	inputs  bool
	uploads bool
	config  bool
}

func (p *contentRetentionPlan) include(at time.Time) {
	if !at.IsZero() && (p.next.IsZero() || at.Before(p.next)) {
		p.next = at
	}
}

func (p *contentRetentionPlan) merge(other contentRetentionPlan) {
	p.include(other.next)
	p.holder = p.holder || other.holder
	p.inputs = p.inputs || other.inputs
	p.uploads = p.uploads || other.uploads
	p.config = p.config || other.config
}

type contentRetentionChange uint32

const (
	contentInputChanged contentRetentionChange = 1 << iota
	contentInputReleased
	contentOutputChanged
	contentUploadChanged
	contentHolderChanged
)

type contentRetentionEvents struct {
	changes atomic.Uint32
	wake    chan struct{}
}

func (c *runtimeContent) retentionChanged(change contentRetentionChange) {
	if c == nil {
		return
	}
	events := c.retention.Load()
	if events == nil {
		return
	}
	events.changes.Or(uint32(change))
	select {
	case events.wake <- struct{}{}:
	default:
	}
}

// retentionWriterRecords signals settled writer mutations, including Abort,
// using the same bounded CAS that the facade supplies by default.
type retentionWriterRecords struct {
	casapi.Store
	changed func()
}

func (s retentionWriterRecords) Write(path string, base casapi.Value, data []byte) error {
	if err := s.Store.Write(path, base, data); err != nil {
		return err
	}
	s.changed()
	return nil
}

func (c *runtimeContent) serveInputRetention(ctx context.Context, configInvalidated func() <-chan struct{}) func() {
	if c == nil {
		return func() {}
	}
	events := &contentRetentionEvents{wake: make(chan struct{}, 1)}
	c.retention.Store(events)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer c.retention.CompareAndSwap(events, nil)
		c.runContentRetention(ctx, events, configInvalidated)
	}()
	return func() { <-done }
}

func (c *runtimeContent) runContentRetention(ctx context.Context, events *contentRetentionEvents, configInvalidated func() <-chan struct{}) {
	var configChanged <-chan struct{}
	if configInvalidated != nil {
		configChanged = configInvalidated()
	}
	var inputs, outputs, pagePlan contentRetentionPlan
	inputAt, outputAt := c.clock(), c.clock()
	var rescanOutputs bool
	requestOutputs := func() {
		// Finish the bounded traversal before reconsidering the earlier
		// names a concurrent event may have changed.
		rescanOutputs = rescanOutputs || c.outputCursor != ""
		outputAt = c.paceOutputRetention(c.clock())
	}
	for ctx.Err() == nil {
		now := c.clock()
		if !inputAt.IsZero() && !now.Before(inputAt) {
			_, inputs = c.planInputRetention(ctx)
			inputAt = inputs.next
		}
		if !outputAt.IsZero() && !c.clock().Before(outputAt) {
			pass := c.serveOutputRetention(ctx)
			if pass.skipped != "" || pass.failures != 0 {
				pass.plan.include(c.clock().Add(outputSweepInterval))
			}
			pagePlan.merge(pass.plan)
			switch {
			case c.outputCursor != "":
				outputAt = c.paceOutputRetention(c.clock())
			default:
				outputs, pagePlan = pagePlan, contentRetentionPlan{}
				outputAt = outputs.next
				if rescanOutputs {
					outputAt = c.clock()
				}
				outputAt = c.paceOutputRetention(outputAt)
				rescanOutputs = false
			}
		}
		timer, alarm := contentRetentionAlarm(c.clock(), inputAt, outputAt)
		select {
		case <-ctx.Done():
		case <-alarm:
		case <-configChanged:
			configChanged = configInvalidated()
			if outputs.config || pagePlan.config {
				requestOutputs()
			}
		case <-events.wake:
			change := contentRetentionChange(events.changes.Swap(0))
			if change&contentInputChanged != 0 || change&contentHolderChanged != 0 && inputs.holder {
				inputAt = c.clock()
			}
			if change&contentOutputChanged != 0 ||
				change&(contentInputChanged|contentInputReleased) != 0 && (outputs.inputs || pagePlan.inputs) ||
				change&contentUploadChanged != 0 && (outputs.uploads || pagePlan.uploads) ||
				change&contentHolderChanged != 0 && (outputs.holder || pagePlan.holder) {
				requestOutputs()
			}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (c *runtimeContent) paceOutputRetention(at time.Time) time.Time {
	if floor := c.lastOutputPass.Add(outputSweepInterval); !at.IsZero() && !c.lastOutputPass.IsZero() && at.Before(floor) {
		return floor
	}
	return at
}

func contentRetentionAlarm(now, inputAt, outputAt time.Time) (*time.Timer, <-chan time.Time) {
	if inputAt.IsZero() || !outputAt.IsZero() && outputAt.Before(inputAt) {
		inputAt = outputAt
	}
	if inputAt.IsZero() {
		return nil, nil
	}
	timer := time.NewTimer(max(0, inputAt.Sub(now)))
	return timer, timer.C
}
