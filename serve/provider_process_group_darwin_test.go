package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A group with a living member is not gone; one of ended, unreaped members,
// or of none, is.
func TestProcessGroupWithOnlyEndedMembersIsGone(t *testing.T) {
	member := func(stat int8) unix.KinfoProc {
		var p unix.KinfoProc
		p.Proc.P_stat = stat
		return p
	}
	for _, c := range []struct {
		name    string
		procs   []unix.KinfoProc
		running bool
	}{
		{"none", nil, false},
		{"zombie", []unix.KinfoProc{member(zombieState)}, false},
		{"living", []unix.KinfoProc{member(2)}, true},
		{"zombie and living", []unix.KinfoProc{member(zombieState), member(2)}, true},
	} {
		if got := anyRunning(c.procs); got != c.running {
			t.Errorf("%s: running %v, want %v", c.name, got, c.running)
		}
	}
}
