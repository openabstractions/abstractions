package presence

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// One Snapshot answers readiness, closure and the lease together, so a
// reader never mixes a state from before a change with a lease from after it.
func TestSnapshotReadsTheLeaseWithTheState(t *testing.T) {
	a := new(Admission)
	now := time.Now()
	a.Confirm(now.Add(time.Minute))
	state := a.Snapshot()
	if !state.Ready || state.Closed || !state.Within(now) || state.Within(now.Add(2*time.Minute)) {
		t.Fatal("a confirmed admission reads as outside its lease", state)
	}
	a.SetHeld(true)
	if !a.Snapshot().Within(now.Add(time.Hour)) {
		t.Fatal("a held admission has a lease end")
	}
	a.Retire()
	if state := a.Snapshot(); !state.Closed || state.Ready || !state.Within(now) {
		t.Fatal("retirement read with a different lease", state)
	}
}

// A lost chat names its cause after the caller's PlainAfter, and after 10 s
// when the caller gives none.
func TestUnavailableNamesTheCauseAfterPlainAfter(t *testing.T) {
	cause := errors.New("presence down")
	named := func(a *Admission, lost time.Duration) bool {
		a.NoteLoss(cause, time.Now().Add(-lost))
		_, detail := a.Unavailable()
		return strings.Contains(detail, "has not reconnected this chat")
	}
	if named(new(Admission), 5*time.Second) || !named(new(Admission), 11*time.Second) {
		t.Fatal("a gate without PlainAfter does not wait 10 s")
	}
	if !named(&Admission{PlainAfter: func() time.Duration { return 150 * time.Millisecond }}, time.Second) {
		t.Fatal("the caller's PlainAfter was not used")
	}
}
