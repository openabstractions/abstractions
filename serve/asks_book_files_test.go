package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A factory reset takes every file of the Book family in one step: after
// it, the next start finds no Book and imports nothing, and --restore
// brings every file back as it was.
func TestResetTakesBothBookFilesAndImportsNothing(t *testing.T) {
	r, _ := resetFixture(t)
	state := filepath.Join(r.Local, "openabstractions", "runtime-v1")
	dir := filepath.Join(state, "asks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Asked and answered in the form of the versions before, then updated.
	old, err := asks.LoadApplicationBook(filepath.Join(dir, asks.PreviousBookFileName))
	if err != nil {
		t.Fatal(err)
	}
	asked, _, err := old.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := old.AnswerApplication(asked.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if _, err := asks.OpenApplicationBook(dir); err != nil {
		t.Fatal(err)
	}
	resetWrite(t, filepath.Join(dir, asks.BookFileName+".set-aside"), "{\"id\":\"kept\"}\n")
	resetWrite(t, filepath.Join(dir, asks.BookFileName+".bad-20261223T000000.000000000Z"), "{")
	family, err := asksBookFiles(state)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, path := range family {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("family member %s: %v", path, err)
		}
		before[path] = data
	}
	if len(before) != 4 {
		t.Fatalf("the Book family: %v", family)
	}
	paths, err := settingsPaths(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := moveSettings(context.Background(), paths, "fixture", os.Rename, io.Discard); err != nil {
		t.Fatal(err)
	}
	for path := range before {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the reset left %s: %v", path, err)
		}
	}
	journal := ""
	err = filepath.WalkDir(r.Local, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".oa-reset-fixture.manifest.json") {
			journal = path
		}
		return err
	})
	if err != nil || journal == "" {
		t.Fatalf("the reset journal: %q %v", journal, err)
	}
	fresh, err := asks.OpenApplicationBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.OpenAfterRights(func() (string, error) { return "epoch-after-reset", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if _, found, err := fresh.ApplicationRecord(asked.ID); found || err != nil {
		t.Fatalf("the answer came back after the reset: %v %v", found, err)
	}
	if err := os.Remove(filepath.Join(dir, asks.BookFileName)); err != nil {
		t.Fatal(err)
	}
	if err := restoreSettings(context.Background(), r, journal, io.Discard); err != nil {
		t.Fatal(err)
	}
	for path, data := range before {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("restore did not bring back %s: %v", path, err)
		}
	}
}

// The installer's maintenance lists name both Book files of the family.
func TestInstallerListsNameTheBookFamily(t *testing.T) {
	for _, list := range []string{privateInput(t, "..", "installer", "OAMaintenance.psm1"), privateInput(t, "..", "installer", "test_maintenance.ps1")} {
		data, err := os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{asks.PreviousBookFileName, asks.BookFileName} {
			if !bytes.Contains(data, []byte("'asks/"+name+"'")) {
				t.Fatalf("installer/%s does not name asks/%s", list, name)
			}
		}
	}
}

// The runtime's start retires an answer that gives something when an
// older version wrote its own Book in between and the answer's receipt is
// gone from the rights state; a refusal keeps its effect.
func TestStartRetiresAnswersAnOlderVersionMayHaveUndone(t *testing.T) {
	options, _ := isolatedRuntime(t)
	start := func() *runtimeAsks {
		t.Helper()
		policy, err := composeRights(options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(policy.close)
		questions, err := composeAsks(options, policy, func(error) {})
		if err != nil {
			t.Fatalf("the runtime did not start: %v", err)
		}
		// As the runtime's start does once the rights are configured.
		if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
			t.Fatal(err)
		}
		questions.openAfterRights(t.Context(), policy.policy, false)
		return questions
	}
	a := start()
	ask := func(requestKey, host, option string) string {
		t.Helper()
		r, _, err := a.book.AskApplication("app-scope", "test app", requestKey, "download.reach", map[string]string{"host": host}, listen.Seen{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.book.AnswerApplication(r.ID, option); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	allowed, refused := ask("req-allow", "allow.example", "allow"), ask("req-refuse", "refuse.example", "refuse")
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	// An older version starts and writes its own Book.
	resetWrite(t, filepath.Join(state, "asks", asks.PreviousBookFileName), `{"asks":[],"profile":"asks-application@13"}`)
	a = start()
	if _, found, err := a.book.ApplicationRecord(allowed); found || err != nil {
		t.Fatalf("the Allow without its receipt still answers: %v %v", found, err)
	}
	if r, found, err := a.book.ApplicationRecord(refused); !found || err != nil || r.Yes {
		t.Fatalf("the refusal lost its effect: %+v %v %v", r, found, err)
	}
}

// A reset under an older version moves the rights decisions file and the
// previous Book and leaves this version's Book: the next start of this
// version sees a new rights epoch, keeps its Book aside, and no answer from
// before the reset decides anything.
func TestStartAfterAnOlderVersionsResetForgetsTheBook(t *testing.T) {
	options, _ := isolatedRuntime(t)
	start := func() *runtimeAsks {
		t.Helper()
		policy, err := composeRights(options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(policy.close)
		questions, err := composeAsks(options, policy, func(error) {})
		if err != nil {
			t.Fatalf("the runtime did not start: %v", err)
		}
		// As the runtime's start does once the rights are configured.
		if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
			t.Fatal(err)
		}
		questions.openAfterRights(t.Context(), policy.policy, false)
		return questions
	}
	a := start()
	r, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.book.AnswerApplication(r.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	a = start()
	if _, found, err := a.book.ApplicationRecord(r.ID); !found || err != nil {
		t.Fatalf("a start with the same rights state lost the answer: %v %v", found, err)
	}
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rights/decisions.json", "asks/" + asks.PreviousBookFileName} {
		if err := os.Remove(filepath.Join(state, filepath.FromSlash(name))); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	a = start()
	if _, found, err := a.book.ApplicationRecord(r.ID); found || err != nil {
		t.Fatalf("the answer from before the reset still decides: %v %v", found, err)
	}
	if kept, _ := filepath.Glob(filepath.Join(state, "asks", asks.BookFileName+".bad-*")); len(kept) != 1 {
		t.Fatalf("the Book from before the reset is not kept: %v", kept)
	}
}

// A runtime state written by .4 whose Book holds a notifier row, an
// enrollment Keep and an Allow keeps every answer through the update: the
// enrollment's evidence record is in the Book after the start.
func TestStartKeepsTheAnswersOfANotifiedPreviewBook(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(privateInput(t, "..", "openabstractions-flat", "abstraction-asks", "go", "testdata", "published", "0.9.1-preview.4", "notified.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	resetWrite(t, filepath.Join(state, "asks", asks.PreviousBookFileName), strings.ReplaceAll(string(raw), "FIXTURE-ACCOUNT", owner.Uid))
	policy, err := composeRights(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	questions, err := composeAsks(options, policy, func(error) {})
	if err != nil {
		t.Fatalf("the runtime did not start: %v", err)
	}
	if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
		t.Fatal(err)
	}
	questions.openAfterRights(t.Context(), policy.policy, false)
	for _, want := range []struct{ key, option string }{{"application.agent_enrollment", "keep"}, {"rights.first_use", "allow"}} {
		found := false
		for _, line := range strings.Split(string(raw), `{"id":"`)[1:] {
			id := line[:strings.Index(line, `"`)]
			if !strings.Contains(line, `"option":"`+want.option+`"`) {
				continue
			}
			r, held, err := questions.book.ApplicationRecord(id)
			if err != nil || !held || r.Option != want.option {
				t.Fatalf("the %s answer %s after the start: held %v, %+v, %v", want.key, id, held, r, err)
			}
			found = true
		}
		if !found {
			t.Fatalf("the fixture holds no %s answer", want.option)
		}
	}
}
