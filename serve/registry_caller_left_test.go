package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestRegistryCallerThatHungUpIsNotLogged(t *testing.T) {
	var logged []error
	h := &registryHost{ctx: t.Context(), report: func(err error) { logged = append(logged, err) }}
	h.reportCall(fmt.Errorf("reply: %w", io.ErrClosedPipe))
	if len(logged) != 0 {
		t.Fatal(logged)
	}
	h.reportCall(errors.New("decode: bad frame"))
	if len(logged) != 1 {
		t.Fatal(logged)
	}
}

func TestUndecidedStandingNamesItsProgramAndHost(t *testing.T) {
	err := namedStanding(standingUndecided(rwire.DecisionOutcomeUnavailable), inference.Subject{Account: "a", Program: `C:\apps\chat.exe`}, "local")
	if err == nil || !strings.Contains(err.Error(), "standing decision: unavailable: complete on host:local for C:\\apps\\chat.exe") {
		t.Fatal(err)
	}
	if !errors.Is(namedStanding(errPairingBusy, inference.Subject{}, "local"), errPairingBusy) {
		t.Fatal("busy changed")
	}
}
