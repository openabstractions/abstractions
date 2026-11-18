package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// A saved permission reads back as the reviewed one when the Panel or the
// program was named with a short folder name; another program never does.
func TestReviewReadbackAcceptsAShortFolderName(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "a folder with a long name")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	long, other := filepath.Join(folder, "python.exe"), filepath.Join(folder, "other.exe")
	for _, path := range []string{long, other} {
		if err := os.WriteFile(path, []byte("inert program fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	short := factsShortPath(t, long)
	read := func(program, setter string) rights.RuleRead {
		return rights.RuleRead{Outcome: rights.RuleReadOutcomeFound, Record: &rights.RuleRecord{
			Rule:  rights.PolicyRule{Subject: rights.Subject{Account: "person", Program: program}, Action: "a", Resource: "r", Permit: true},
			SetBy: rights.Subject{Account: "person", Program: setter}, Why: "why", SetAt: time.Now().UTC().Format(time.RFC3339Nano)}}
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: "person", Program: short}, Action: "a", Resource: "r", Permit: true}
	setter := rights.Subject{Account: "person", Program: short}
	if !reviewRecordMatches(read(long, long), rule, setter, "why") {
		t.Fatalf("%s does not read back as %s", long, short)
	}
	if reviewRecordMatches(read(other, long), rule, setter, "why") || reviewRecordMatches(read(long, other), rule, setter, "why") {
		t.Fatal("another program reads back as the reviewed one")
	}
	refused := read(long, long)
	refused.Record.Rule.Permit = false
	if reviewRecordMatches(refused, rule, setter, "why") {
		t.Fatal("a refusal reads back as the reviewed permission")
	}
}
