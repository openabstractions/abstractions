//go:build windows

package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// readAllQuestionGrants reads every page of question id's list, as the
// window's Details do.
func readAllQuestionGrants(t *testing.T, a *allowRun, id string, limit int64) ([]applications.QuestionGrantLine, int) {
	t.Helper()
	var lines []applications.QuestionGrantLine
	cursor, pages := "", 0
	for {
		page := a.d.questionGrantsPage(a.ctx, id, cursor, limit)
		if page.Outcome != applications.OutcomePage {
			t.Fatalf("page %d of question %s: %s %s", pages, id, page.Outcome, page.Reason)
		}
		if !applicationV3ReplyFits(page) {
			t.Fatalf("page %d does not fit one reply", pages)
		}
		lines, cursor, pages = append(lines, page.Lines...), page.Cursor, pages+1
		if cursor == "" {
			return lines, pages
		}
	}
}

// commandRequests are n distinct app command requests an app may make.
func commandRequests(n int, purpose string) []registration.RequestedPermission {
	var requests []registration.RequestedPermission
	for i := 0; len(requests) < n; i++ {
		for _, class := range []string{"read", "propose", "reveal", "edit", "commit", "spend"} {
			if len(requests) < n {
				requests = append(requests, allowRequest("abstraction.facade/command."+class, fmt.Sprintf("app:target%02d", i), purpose))
			}
		}
	}
	return requests
}

// An app asks for more than the question's slot holds: the Details list
// every request, and Allow grants exactly those.
func TestDetailsListEveryGrantedRequest(t *testing.T) {
	a := newAllowRun(t, append(slices.Clone(allowRequests), commandRequests(24, "To work in your other apps")...))
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	if !strings.Contains(q.Content.Slots["requests"], "listed under Details") {
		t.Fatalf("the slot holds every request: %q", q.Content.Slots["requests"])
	}
	shown := a.shownGrants(t, q.ID)
	lines, _ := readAllQuestionGrants(t, a, q.ID, 128)
	if len(lines) != len(shown) || len(shown) < 20 {
		t.Fatalf("the Details list %d lines for %d requests", len(lines), len(shown))
	}
	for i, g := range shown {
		if lines[i].Words != g.Words || lines[i].Purpose != g.Purpose {
			t.Fatalf("Details line %d reads %+v for %+v", i, lines[i], g)
		}
	}
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	for _, g := range shown {
		if !a.permitted(t, g.Action, g.Resource) {
			t.Fatalf("Allow did not grant the listed %q (%s %s)", g.Words, g.Action, g.Resource)
		}
	}
	if a.permitted(t, ActionApplicationManage, rights.ResourceAccount) {
		t.Fatal("Allow granted a request the Details did not list")
	}
}

// The list the question recorded is gone from the content store: the
// Details read unavailable, and Allow grants nothing and asks again.
func TestMissingGrantListAsksAgain(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	entry, _ := a.d.readQuestionGrants(q.ID)
	store, err := a.d.grantListStore()
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := store.Find(entry.Digest)
	if !ok {
		t.Fatal("the list is not stored")
	}
	if err := os.Remove(store.Path(ref)); err != nil {
		t.Fatal(err)
	}
	if page := a.d.questionGrantsPage(a.ctx, q.ID, "", 128); page.Outcome != applications.OutcomeUnavailable || page.Reason != "list" {
		t.Fatalf("the Details of a lost list: %+v", page)
	}
	answer(t, a.f, q.ID, "keep")
	a.askedAgain(t, q.ID)
	if a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
		t.Fatal("Allow on a lost list granted a request")
	}
}

// An app's long list with long purposes arrives whole, in pages of the
// reader's limit; a cursor of another list reads stale.
func TestDetailsReadEveryPageOfALongList(t *testing.T) {
	a := newAllowRun(t, commandRequests(120, strings.Repeat("p", 1024)))
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	list := a.shownGrants(t, q.ID)
	if len(list) <= 100 {
		t.Fatalf("the list holds %d requests", len(list))
	}
	lines, pages := readAllQuestionGrants(t, a, q.ID, 50)
	if pages != (len(list)+49)/50 || len(lines) != len(list) {
		t.Fatalf("%d lines in %d pages", len(lines), pages)
	}
	if whole, _ := readAllQuestionGrants(t, a, q.ID, 128); len(whole) != len(list) {
		t.Fatalf("%d lines at limit 128", len(whole))
	}
	for i, line := range lines {
		if line.Words != list[i].Words || line.Purpose != list[i].Purpose {
			t.Fatalf("line %d arrived cut or out of order", i)
		}
	}
	first := a.d.questionGrantsPage(a.ctx, q.ID, "", 128)
	if other := a.d.questionGrantsPage(a.ctx, "another-question", first.Cursor, 128); other.Outcome == applications.OutcomePage {
		t.Fatalf("another question took the cursor: %+v", other.Outcome)
	}
	if stale := a.d.questionGrantsPage(a.ctx, q.ID, questionGrantsCursor(q.ID, "sha256:other", 1), 128); stale.Outcome != applications.OutcomeStale {
		t.Fatalf("a cursor of another list: %s", stale.Outcome)
	}
}
