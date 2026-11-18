package main

import (
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// slowRightsHold is how long the test holds the rights file: twice the
// decision read budget, within which an unrepaired check gives up, and a
// fifth of the default call budget the repaired check waits.
const slowRightsHold = 2 * rights.DecisionReadBudget

// A call that states no time limit gives its permission check the default
// call budget (ipc_default_call_budget_ms). A rights file another program
// holds for longer than the decision read budget, here twice that budget,
// delays the check, and the announcement is decided once the file reads.
func TestAnUndatedCallsPermissionCheckWaitsForASlowRightsFile(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	// A save drops the held bytes: the next check reads the file.
	if err := f.g.policy.policy.Set(f.subject, ActionApplicationRead, "app:other", true); err != nil {
		t.Fatal(err)
	}
	release := holdFileUnshared(t, f.rightsPath)
	time.AfterFunc(slowRightsHold, release)
	presence := legacy.ApplicationPresence{Application: "fixture", Instance: f.instance, LeaseMs: 30000, Interfaces: []legacy.ApplicationInterface{}, Contexts: []legacy.ApplicationContext{{Name: "view", Revision: "r1"}}}
	change, err := f.undated(t.Context()).Announce(receiptKey(2, time.Now()), presence)
	if err != nil || change.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("an undated announcement while the rights file was held: %+v %v", change, err)
	}
}
