package appstate

import (
	"testing"
	"time"
)

func TestRunningAppNeedsRestartUntilItsHelperAttaches(t *testing.T) {
	update := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	f := Facts{AppInstalled: true, EverOn: true, Checked: true, Connected: true, UpdatedAt: update, RunningAtUpd: true, AttachedAt: update.Add(-time.Hour)}
	if got := Decide(f); got != NeedsRestart {
		t.Fatalf("before an attach: %s", got)
	}
	f.AttachedAt = update.Add(time.Minute)
	if got := Decide(f); got != Connected {
		t.Fatalf("after an attach: %s", got)
	}
	f.RunningAtUpd, f.AttachedAt = false, time.Time{}
	if got := Decide(f); got != Connected {
		t.Fatalf("app not running at the update: %s", got)
	}
}

func TestAnUnansweredCheckNeverReadsNotConnected(t *testing.T) {
	f := Facts{AppInstalled: true, EverOn: true, Checked: false, Connected: true}
	if got := Decide(f); got != CouldntCheck {
		t.Fatalf("an unanswered check reads %s", got)
	}
	f.TurnedOff = true
	if got := Decide(f); got != TurnedOff {
		t.Fatalf("Turn off reads %s", got)
	}
}
