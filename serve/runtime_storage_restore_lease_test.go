package main

import (
	"context"
	"testing"
	"time"

	resclient "github.com/openabstractions/abstraction-resource/go/client"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type recordingLeases struct {
	absentLeases
	acquiredFor chan rwire.Subject
}

func (r recordingLeases) AcquireForContext(_ context.Context, subject rwire.Subject, _ string, _ int64, _ time.Duration) (resclient.AcquireResult, error) {
	r.acquiredFor <- subject
	return resclient.AcquireResult{Outcome: resclient.AcquireOutcomeNotPermitted}, nil
}

// The runtime's content composition names its own resource service for an
// archive restore's wake, and the restore asks it for the restoring program.
func TestArchiveRestoreAsksTheRuntimesOwnResourceService(t *testing.T) {
	options, _ := isolatedRuntime(t)
	content, err := composeContent(options, options.stateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if leases, ok := content.wakeLeases.(*runtimeLeases); !ok || leases.options.stateDir != options.stateDir {
		t.Fatalf("the content's wake leases are %T, want this runtime's own", content.wakeLeases)
	}
	asked := make(chan rwire.Subject, 1)
	content.wakeLeases = recordingLeases{acquiredFor: asked}
	subject := rwire.Subject{Account: "account", Program: "/Applications/Example.app/Contents/MacOS/example"}
	if _, err := content.archiveRestoreWake(subject).Hold("Storage", "restore"); err == nil {
		t.Fatal("a refused lease was held")
	}
	if got := <-asked; got != subject {
		t.Fatalf("the restore asked for %+v, want %+v", got, subject)
	}
}
