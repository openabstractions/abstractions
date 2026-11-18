package main

import (
	"testing"

	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// recordingLeases answers AcquireFor with not_permitted and records the
// subject it was asked for; every other call is outside this test.
type recordingLeases struct {
	resclient.Leases
	acquiredFor chan rwire.Subject
}

func (r recordingLeases) AcquireFor(subject rwire.Subject, _ string, _, _ int64) (resclient.AcquireResult, error) {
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
	if content.wakeLeases == nil {
		t.Fatal("the content has no wake leases of this runtime's own")
	}
	asked := make(chan rwire.Subject, 1)
	content.wakeLeases = resclient.NewLeasesClient(&resclient.LeasesDispatcher{Handler: recordingLeases{acquiredFor: asked}})
	subject := rwire.Subject{Account: "account", Program: "/Applications/Example.app/Contents/MacOS/example"}
	if _, err := content.archiveRestoreWake(subject).Hold("Storage", "restore"); err == nil {
		t.Fatal("a refused lease was held")
	}
	if got := <-asked; got != subject {
		t.Fatalf("the restore asked for %+v, want %+v", got, subject)
	}
}
