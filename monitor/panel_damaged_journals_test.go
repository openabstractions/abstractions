package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
)

// journalAudit serves the Panel's audit read from a model-call journal the
// runtime's inference service opened.
type journalAudit struct{ j *inference.Journal }

func (a journalAudit) Audit(cursor, maxEntries int64) (iclient.AuditPage, error) {
	return a.j.Page(cursor, maxEntries), nil
}

func (journalAudit) Hosts() (iclient.HostList, error) {
	return iclient.HostList{Outcome: iclient.ListOutcomePage}, nil
}

// TestPanelPagesReadDamagedJournals opens three damaged model-call journals,
// a missing line, a torn last line and a line with an unknown field, with
// the runtime's journal reader, and requires the app page's model calls to
// read as a page with every intact call.
func TestPanelPagesReadDamagedJournals(t *testing.T) {
	// Calls match their app by an absolute path on this system.
	program := filepath.Join(t.TempDir(), "app.exe")
	savedReader, savedProviders := appInferenceReader, readProviderDeclarations
	t.Cleanup(func() { appInferenceReader, readProviderDeclarations = savedReader, savedProviders })
	readProviderDeclarations = func(context.Context) []providerState { return nil }
	damages := map[string]func(lines [][]byte) []byte{
		"missing line": func(lines [][]byte) []byte { return bytes.Join(append(lines[:2:2], lines[3:]...), nil) },
		"torn line": func(lines [][]byte) []byte {
			last := lines[len(lines)-2]
			return append(bytes.Join(lines[:len(lines)-2], nil), last[:len(last)/2]...)
		},
		"unknown field": func(lines [][]byte) []byte {
			lines[2] = append([]byte(`{"field_from_a_later_release":1,`), lines[2][1:]...)
			return bytes.Join(lines, nil)
		},
	}
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			j, err := inference.OpenJournal(path, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			for range 5 {
				if err := j.Append(inference.Record{Program: program, Model: "m", Outcome: "completed"}); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, damage(bytes.SplitAfter(data, []byte("\n"))), 0o600); err != nil {
				t.Fatal(err)
			}
			if j, err = inference.OpenJournal(path, 0, nil); err != nil {
				t.Fatalf("the runtime refused the damaged journal: %v", err)
			}
			appInferenceReader = func(context.Context) (appInferenceRead, error) { return journalAudit{j}, nil }
			var facts appFacts
			newTestPanel(t).appCallFacts(t.Context(), &sameProgram{program: program, seen: map[string]bool{}}, fwire.ApplicationPage{}, &facts)
			if facts.CallsOutcome != "page" || len(facts.Calls) < 4 {
				t.Fatalf("model calls read %q with %d calls", facts.CallsOutcome, len(facts.Calls))
			}
		})
	}
}
