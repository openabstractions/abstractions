package main

import (
	"context"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// setupApplicationsFake is the applications directory the Panel's tests
// read, register, remove and activate through.
type setupApplicationsFake struct {
	page          fwire.ApplicationPage
	registerCalls int
	registered    fwire.ApplicationDescriptor
	registerReply fwire.ApplicationChange
	removeCalls   int
	removeReply   fwire.ApplicationChange
	activateCalls int
	removed       []string
}

func (f *setupApplicationsFake) Register(_ context.Context, descriptor fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
	f.registerCalls++
	f.registered = descriptor
	return f.registerReply, nil
}

func (f *setupApplicationsFake) Observe(context.Context, string, int64) (fwire.ApplicationPage, error) {
	return f.page, nil
}

func (f *setupApplicationsFake) Remove(_ context.Context, name string) (fwire.ApplicationChange, error) {
	f.removed = append(f.removed, name)
	f.removeCalls++
	return f.removeReply, nil
}

func (f *setupApplicationsFake) Activate(context.Context, string) (fwire.ApplicationActivationResult, error) {
	f.activateCalls++
	return fwire.ApplicationActivationResult{Outcome: fwire.ApplicationActivationOutcomeNotReady}, nil
}
