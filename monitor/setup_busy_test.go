package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Journey suite, 2026-11-10: a second step-starting Setup request sent while
// a step runs is refused at once with the running step; it never waits for
// the step and never starts another one.
func TestSetupRefusesASecondStepWhileOneRuns(t *testing.T) {
	p := &servicePanel{}
	p.setupActionMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	_, end := p.beginSetupStep("pytorch-engine", "install", ctx, cancel)
	body := `{"component_id":"lemonade","plan_id":"plan-1","confirm":true}`
	for name, handler := range map[string]http.HandlerFunc{
		"settle-removal": p.setupSettleRemoval,
		"install":        p.setupInstall,
		"advance-next":   p.setupAdvanceNext,
		"advance":        p.setupAdvance,
	} {
		w := httptest.NewRecorder()
		began := time.Now()
		handler(w, httptest.NewRequest(http.MethodPost, "/setup/"+name, strings.NewReader(body)))
		if took := time.Since(began); took > 100*time.Millisecond {
			t.Fatalf("%s waited %v", name, took)
		}
		var reply setupBusyReply
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &reply) != nil || !reply.Busy || reply.Error != "Another Catalog step is running." {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		if a := reply.Actions["pytorch-engine"]; a.Kind != "install" || len(reply.Actions) != 1 {
			t.Fatalf("%s: running steps %+v", name, reply.Actions)
		}
	}
	end()
	cancel()
	p.setupActionMu.Unlock()
	if _, ok := p.setupOutcomesNow()["lemonade"]; ok {
		t.Fatal("a refused request recorded an outcome")
	}
}

// Reads never wait on the Setup action lock: GET /setup/modelhost/coding
// answers while a step holds it.
func TestSetupReadsDoNotWaitOnTheStepLock(t *testing.T) {
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}
	panel := &servicePanel{setupJournal: &journal}
	call := installHandlerFor(panel.handler("setup-test-key"))
	panel.setupActionMu.Lock()
	defer panel.setupActionMu.Unlock()
	for _, path := range []string{"/setup/modelhost/coding"} {
		answered := make(chan int, 1)
		go func() { answered <- call("GET", path, "").Code }()
		select {
		case <-answered:
		case <-time.After(testWait(t)):
			t.Fatalf("GET %s waited behind the step lock", path)
		}
	}
}

// The Panel has no route that opens the installed Setup's own Modify page:
// a GET or a confirmed POST to the retired /setup/maintenance path is not
// found, and the Setup page calls no such path.
func TestSetupOpensNoInstalledSetupMaintenance(t *testing.T) {
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}
	panel := &servicePanel{setupJournal: &journal}
	call := installHandlerFor(panel.handler("setup-test-key"))
	for _, method := range []string{"GET", "POST"} {
		if got := call(method, "/setup/maintenance", `{"plan_id":"historical","confirm":true}`); got.Code != http.StatusNotFound {
			t.Fatalf("%s /setup/maintenance answered %d: %s", method, got.Code, got.Body.String())
		}
	}
	if strings.Contains(setupPage, "/setup/maintenance") {
		t.Fatal("the Setup page still calls /setup/maintenance")
	}
}
