package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// swappingIntegration replaces the helper's file during the first host read
// and answers no read until then, as a package that swaps the helper while
// the start check runs.
type swappingIntegration struct {
	*standInIntegration
	once sync.Once
	swap func()
}

func (s *swappingIntegration) host(ctx context.Context, name string) (hostFacts, error) {
	swapped := false
	s.once.Do(func() { s.swap(); swapped = true })
	if swapped {
		return hostFacts{}, oasetup.ErrHeldProgramReplaced
	}
	return s.standInIntegration.host(ctx, name)
}

func checkAgainHelper(t *testing.T, host *applicationsHost) string {
	t.Helper()
	helper := filepath.Join(t.TempDir(), "oa-codex-integration.exe")
	if err := os.WriteFile(helper, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	host.helperPath = func(string) string { return helper }
	return helper
}

// A helper swapped during the start check is checked again with no other
// event, and its row reads connected.
func TestASwappedHelperIsCheckedAgainWithoutAnotherEvent(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`)
	helper := checkAgainHelper(t, host)
	host.integrationCalls = &swappingIntegration{standInIntegration: stand, swap: func() {
		if err := os.Rename(helper, helper+".old"); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(helper, []byte("new"), 0o600); err != nil {
			t.Error(err)
		}
	}}
	var passes atomic.Int32
	run.d.integrationRecheck = func() {
		passes.Add(1)
		host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the swap: %+v", row)
	}
	if passes.Load() != 1 {
		t.Fatalf("passes after one swap: %d", passes.Load())
	}
}

// A helper that never answers is checked again once per real event: the
// same file asks for no further pass, and each opening of the Apps page asks
// for one, while a page waiting for changes asks for none.
func TestASilentHelperIsCheckedOncePerEvent(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	checkAgainHelper(t, host)
	stand.silent = true
	var passes atomic.Int32
	run.d.integrationRecheck = func() { passes.Add(1) }
	run.d.connectionsOpened = host.pageOpened
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if passes.Load() != 0 {
		t.Fatalf("an unchanged silent helper asked for %d passes", passes.Load())
	}
	page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
	if passes.Load() != 1 {
		t.Fatalf("one opening asked for %d passes", passes.Load())
	}
	run.d.observeConnections(t.Context(), run.panel, page.Cursor, 0, func() error { return nil })
	if passes.Load() != 1 {
		t.Fatalf("a page reading on asked for %d passes", passes.Load())
	}
	stand.silent = false
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
	if passes.Load() != 1 {
		t.Fatalf("an opening after the answer asked for %d passes", passes.Load())
	}
}

// The Apps page reads every few seconds while it is visible. A silent
// helper is asked for once by the page until a real event: a new helper
// file or an announcement.
func TestPageReadsAskASilentHelperOnceUntilAnEvent(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	helper := checkAgainHelper(t, host)
	stand.silent = true
	var passes atomic.Int32
	run.d.integrationRecheck = func() { passes.Add(1) }
	run.d.connectionsOpened = host.pageOpened
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	read := func(times int) {
		for range times {
			run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
		}
	}
	read(10)
	if passes.Load() != 1 {
		t.Fatalf("ten page reads asked for %d passes", passes.Load())
	}
	if err := os.Rename(helper, helper+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	read(10)
	if passes.Load() != 2 {
		t.Fatalf("page reads after a new helper file asked for %d passes in all", passes.Load())
	}
	host.connectionEvent()
	read(10)
	if passes.Load() != 3 {
		t.Fatalf("page reads after an announcement asked for %d passes in all", passes.Load())
	}
}

// shortRecheckPause makes the pause before a check without an answer is
// made again short for the test.
func shortRecheckPause(t *testing.T) {
	first, most := connectionRecheckFirst, connectionRecheckMost
	connectionRecheckFirst, connectionRecheckMost = time.Millisecond, time.Minute
	t.Cleanup(func() { connectionRecheckFirst, connectionRecheckMost = first, most })
}

// waitForConnectedRow reads the Apps page as an open page does, through the
// long poll from cursor, until the row reads connected or the test ends.
func waitForConnectedRow(t *testing.T, run *removalRun, cursor string) applications.ApplicationConnection {
	t.Helper()
	for t.Context().Err() == nil {
		page := run.d.observeConnections(t.Context(), run.panel, cursor, 1000, func() error { return nil })
		for _, a := range page.Applications {
			if a.Application == "oa-codex-integration" && a.State == applications.ConnectionStateConnected {
				return a
			}
		}
		cursor = page.Cursor
	}
	t.Fatal("the open page never read connected")
	return applications.ApplicationConnection{}
}

// Turn on's settings write got no answer from a helper that started late.
// The open Apps page reads couldn't check, then connected by itself once
// the helper answers, with no click, announcement or new opening.
func TestTurnOnWithoutAnAnswerRecoversOnAnOpenPage(t *testing.T) {
	shortRecheckPause(t)
	run, host, stand := connectAppRun(t, "")
	stand.mu.Lock()
	stand.silent = true
	stand.mu.Unlock()
	run.d.integrationRecheck = func() {
		go host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	}
	run.d.connectionsOpened = host.pageOpened
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err == nil {
		t.Fatal("a silent helper connected")
	}
	stand.mu.Lock()
	page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
	row := applications.ApplicationConnection{}
	for _, a := range page.Applications {
		if a.Application == "oa-codex-integration" {
			row = a
		}
	}
	stand.silent = false
	stand.mu.Unlock()
	if row.State != applications.ConnectionStateCouldntCheck {
		t.Fatalf("before the answer the row reads %+v", row)
	}
	waitForConnectedRow(t, run, page.Cursor)
}

// The helper's announcement after a check without an answer asks for the
// check at once.
func TestAnAnnouncementChecksAnUnansweredAppAgain(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.silent = true
	var passes atomic.Int32
	run.d.integrationRecheck = func() {
		passes.Add(1)
		go host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	}
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err == nil {
		t.Fatal("a silent helper connected")
	}
	page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
	stand.mu.Lock()
	stand.silent = false
	stand.mu.Unlock()
	host.connectionEvent()
	waitForConnectedRow(t, run, page.Cursor)
	if passes.Load() == 0 {
		t.Fatal("the announcement asked for no check")
	}
}

// A helper that stays silent through many checks is given longer pauses up
// to the longest one. The pause never wraps to one that fires at once.
func TestAHelperSilentForManyChecksIsNotCheckedInALoop(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	checkAgainHelper(t, host)
	stand.silent = true
	run.d.integrationRecheck = func() {}
	for i := range 80 {
		host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
		host.connectionChecks.Lock()
		pause := host.connectionRecheckPause["oa-codex-integration"]
		host.connectionChecks.Unlock()
		if pause < connectionRecheckFirst || pause > 2*connectionRecheckMost {
			t.Fatalf("after %d silent checks the pause is %s", i+1, pause)
		}
	}
}
