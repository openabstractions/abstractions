package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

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
		return hostFacts{}, errHeldProgramReplaced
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
