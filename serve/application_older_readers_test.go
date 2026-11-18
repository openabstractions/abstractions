package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// After a connection update commit, the saved self records carry only the
// fields 0.9.0 and 0.9.1 preview 4 know: a program's image at admission stays
// out of a recorded publisher. Records an earlier 0.9.1 build wrote with
// "Image": null are read, and the next save writes them without it.
func TestUpdateCommitSavesRecordsOlderReadersOpen(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pending := prepareAgentUpdateFixture(t, run, request)
	answer(t, run.f, pending.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("approved: %+v", got)
	}
	publishAgentUpdateFixture(t, request)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" {
		t.Fatalf("commit: %+v", got)
	}
	path := filepath.Join(run.d.dir, selfRegisteredFile)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("OA_READ_AFTER_COMMIT"); out != "" {
		if err := os.WriteFile(out, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var saved any
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatal(err)
	}
	publishers := 0
	walkPublishers(saved, func(p map[string]any) {
		publishers++
		if _, ok := p["Image"]; ok {
			t.Errorf("saved publisher carries Image: %v", p)
		}
		p["Image"] = nil
	})
	if publishers == 0 {
		t.Fatal("no recorded publisher")
	}
	faulty, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	marks := map[string]selfMark{}
	if err := decodeApplicationSelfMarks(faulty, &marks); err != nil {
		t.Fatalf("records with Image: null: %v", err)
	}
	clean, err := json.Marshal(marks)
	if err != nil {
		t.Fatal(err)
	}
	var again any
	if err := json.Unmarshal(clean, &again); err != nil {
		t.Fatal(err)
	}
	walkPublishers(again, func(p map[string]any) {
		if _, ok := p["Image"]; ok {
			t.Errorf("next save keeps Image: %v", p)
		}
	})
}

// walkPublishers calls f with each recorded publisher object in v.
func walkPublishers(v any, f func(map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if p, ok := child.(map[string]any); ok && k == "Publisher" {
				if _, signer := p["OriginalName"]; signer {
					f(p)
					continue
				}
			}
			walkPublishers(child, f)
		}
	case []any:
		for _, child := range x {
			walkPublishers(child, f)
		}
	}
}
