package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
)

// An app's key write that finds no secret store on Linux asks the person in
// the app's name and waits within the write's own wait. When the wait ends
// first the refusal names the question; when the person answers Keep within
// the wait, the file store is the account's choice and the same write is
// tried again.
func TestAnAppsRefusedKeyWriteAsksForTheFileStore(t *testing.T) {
	saved := credentialsBackendGOOS
	credentialsBackendGOOS = "linux"
	t.Cleanup(func() { credentialsBackendGOOS = saved })
	questions, book := firstUseBook(t)
	dir := filepath.Join(t.TempDir(), "credentials")
	c := &runtimeCredentials{storeDir: dir, report: func(err error) { t.Error(err) }}
	c.asks.Store(questions)
	app := cwire.Subject{Account: "person", Program: filepath.Join(t.TempDir(), "drafts")}

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	retry, id := c.noSecureStore(ended, app)
	if retry || id == "" {
		t.Fatalf("a write whose wait ended: retry %v, question %q", retry, id)
	}
	history, _, err := book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	var question asks.Record
	for _, r := range history {
		if r.Key == asks.CredentialsFileStoreKey && r.Pending() {
			question = r
		}
	}
	if question.ID != id {
		t.Fatalf("the refusal named %q, the pending question is %q", id, question.ID)
	}
	if linuxStoreChosen(dir) {
		t.Fatal("a pending question chose a store")
	}

	wait, stop := testWaitContext(t, t.Context())
	defer stop()
	go func() {
		for {
			if _, _, err := book.AnswerApplication(question.ID, "keep"); err == nil {
				return
			}
			select {
			case <-wait.Done():
				return
			case <-time.After(questionPoll):
			}
		}
	}()
	if retry, _ := c.noSecureStore(wait, app); !retry {
		t.Fatal("Keep within the write's wait did not let the same write try again")
	}
	if got, err := os.ReadFile(credentials.LinuxStoreMarker(dir)); err != nil || strings.TrimSpace(string(got)) != credentials.StoreFile {
		t.Fatalf("store choice %q, %v; want %q", got, err, credentials.StoreFile)
	}
}
