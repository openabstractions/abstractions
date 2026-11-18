package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

func TestOpenCodeProjectRefusesNativeAuthorityAncestor(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	control := filepath.Join(root, "control")
	inside := filepath.Join(control, "nested")
	for _, dir := range []string{project, control, inside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	code := filepath.Join(control, "owner.exe")
	if err := os.WriteFile(code, []byte("fixture code identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{root, control, inside} {
		if err := rejectBoxAuthorityOverlap("OpenCode", folder, []string{control, code}); err == nil {
			t.Fatalf("authority-containing folder accepted: %s", folder)
		}
	}
	if err := rejectBoxAuthorityOverlap("OpenCode", project, []string{control, code}); err != nil {
		t.Fatalf("separate project refused: %v", err)
	}
}

// TestOpenCodeFolderNeedsThePersonsAllowOfItsOwnQuestion: a folder is given
// to the box only on the operator's Allow of the exact occurrence this
// launcher asked about this box and folder, inside its time (ASK-B1, O6).
func TestOpenCodeFolderNeedsThePersonsAllowOfItsOwnQuestion(t *testing.T) {
	now := time.Now().UTC()
	owner := filepath.Join(t.TempDir(), "openabstractions.exe")
	subject, folder := "box:opencode/0123456789abcdef", filepath.Join(t.TempDir(), "notes")
	manual, responder := asksclient.AnswererOperator, asksclient.AnswererResponder
	allowed := func() asksclient.QuestionContent {
		record := asksclient.RecordMetadata{ID: "question", Asker: asks.AskerDisplay(owner), Key: asks.BoxFolderChangeKey, About: folder,
			Text: "fixture", Option: "allow", Yes: true, Answered: now.Format(time.RFC3339Nano)}
		var content asksclient.QuestionContent
		content.Question.Program = owner
		content.Question.Details.Question.Question = asksclient.OperatorQuestion{Outcome: asksclient.OperatorQuestionOutcomeFound, Record: &record, AnsweredBy: &manual}
		content.Content = &asksclient.CatalogueContent{Slots: map[string]string{"box": subject, "folder": folder}}
		return content
	}
	check := func(c asksclient.QuestionContent) bool {
		return allowedBoxFolder(c, "question", owner, subject, folder, now.Add(-time.Second), now.Add(time.Minute), now)
	}
	if !check(allowed()) {
		t.Fatal("the person's Allow of the launcher's own question was refused")
	}
	for name, change := range map[string]func(*asksclient.QuestionContent){
		"refused":          func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.Option = "refuse" },
		"not yes":          func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.Yes = false },
		"responder":        func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.AnsweredBy = &responder },
		"answerer":         func(c *asksclient.QuestionContent) { c.Question.Details.Question.Answerer = "app:assistant" },
		"unanswered":       func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.AnsweredBy = nil },
		"other occurrence": func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.ID = "other" },
		"other key":        func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.Key = "download.reach" },
		"other about":      func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.About = filepath.Dir(folder) },
		"other box":        func(c *asksclient.QuestionContent) { c.Content.Slots["box"] = "box:opencode/fedcba9876543210" },
		"other folder":     func(c *asksclient.QuestionContent) { c.Content.Slots["folder"] = filepath.Dir(folder) },
		"no content":       func(c *asksclient.QuestionContent) { c.Content = nil },
		"other asker":      func(c *asksclient.QuestionContent) { c.Question.Program = filepath.Join(t.TempDir(), "other.exe") },
		"answered before":  func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.Answered = now.Add(-time.Hour).Format(time.RFC3339Nano) },
		"answered late":    func(c *asksclient.QuestionContent) { c.Question.Details.Question.Question.Record.Answered = now.Add(time.Hour).Format(time.RFC3339Nano) },
	} {
		c := allowed()
		change(&c)
		if check(c) {
			t.Errorf("%s: a folder was given", name)
		}
	}
	if allowedBoxFolder(allowed(), "question", owner, subject, folder, now.Add(-time.Second), now, now) {
		t.Fatal("an expired question gave a folder")
	}
}

func TestOpenCodeFolderMessagesSayWhatChanged(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "notes")
	if got := openCodeProjectMessage(projectwire.ProjectOutcomeGranted, folder); got != "You can use "+folder+" now." {
		t.Fatalf("granted: %q", got)
	}
	for _, outcome := range []projectwire.ProjectOutcome{projectwire.ProjectOutcomePending, projectwire.ProjectOutcomeDenied, projectwire.ProjectOutcomeExpired,
		projectwire.ProjectOutcomeUnavailable, projectwire.ProjectOutcomeApprovedPendingClose, projectwire.ProjectOutcomeReceiptRecorded} {
		if message := openCodeProjectMessage(outcome, folder); !strings.Contains(message, "Access has not changed") || strings.Contains(message, "close") {
			t.Errorf("%s: %q", outcome, message)
		}
	}
}
