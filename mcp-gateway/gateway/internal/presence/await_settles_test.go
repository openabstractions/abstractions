package presence

import (
	"errors"
	"testing"
	"time"
)

// leaseAhead and leaseBehind place a confirmation's expiry in the future
// or the past; no test waits on them.
const (
	leaseAhead  = time.Hour
	leaseBehind = time.Second
)

// A call waiting in Await for an admission in progress returns as soon as
// that admission settles, whichever way it settles; it never waits for the
// caller's own end.
func TestAwaitReturnsWhenTheAdmissionSettles(t *testing.T) {
	refused := errors.New("refused")
	for _, tc := range []struct {
		name   string
		settle func(*Admission)
		want   bool
	}{
		{"confirmed", func(a *Admission) { a.Confirm(time.Now().Add(leaseAhead)) }, true},
		{"refused", func(a *Admission) { a.Refuse(refused, false) }, false},
		{"parked", func(a *Admission) { a.RecordRefusal(refused, false, true) }, false},
		{"final", func(a *Admission) { a.Refuse(refused, true) }, false},
		{"closed", func(a *Admission) { a.Retire() }, false},
		{"confirmed again after its lease lapsed", func(a *Admission) {
			a.Confirm(time.Now().Add(-leaseBehind))
			a.Confirm(time.Now().Add(leaseAhead))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Admission{}
			a.Supervise()
			deadline, ok := t.Context().Deadline()
			if !ok {
				deadline = time.Now().Add(leaseAhead)
			}
			done := make(chan bool, 1)
			go func() { done <- a.Await(t.Context(), deadline) }()
			// The waiter has registered once the owner is asked to try.
			select {
			case <-a.Wanted():
			case <-t.Context().Done():
				t.Fatal("the waiter never asked for an admission")
			}
			tc.settle(a)
			select {
			case got := <-done:
				if got != tc.want {
					t.Fatalf("Await answered %v, want %v", got, tc.want)
				}
			case <-t.Context().Done():
				t.Fatal("Await still waits after the admission settled")
			}
		})
	}
}
